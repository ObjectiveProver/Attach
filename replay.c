/*
 * Copyright (c) 2026 Jaime Hernandez
 * ISC license, see LICENSE.
 *
 * Record of recent pty output kept by the server and replayed to a client
 * when it attaches, so the screen (and the terminal's own scrollback) is
 * restored without the application having to redraw.
 *
 * Two things make a plain byte buffer unsuitable:
 *
 *  - Terminal queries (device attributes, cursor position, colour queries,
 *    ...) must not be replayed: the client's terminal would answer them
 *    again and the answers would reach the application as typed input.
 *    They are dropped before the output is recorded.
 *
 *  - Terminal modes set by output which has already been dropped from the
 *    front of the buffer (bracketed paste, mouse reporting, kitty keyboard
 *    flags, alternate screen, ...) still apply. The modes in effect at the
 *    start of the buffer are tracked and sent before the recorded output.
 *
 *  - Some output does something once, when it is written: it rings the bell,
 *    shows a desktop notification or sets the clipboard. A replay would do it
 *    again, so this is not recorded either.
 */

#define VT_ESC '\033'
#define VT_CAN '\030'
#define VT_SUB '\032'
#define VT_SEQ_MAX 512
/* start of an OSC no terminal knows, which hides text up to the next ESC \ or
 * bell */
#define VT_UNKNOWN_STRING "\033]99999;"
#define KITTY_STACK_MAX 16
#define KITTY_FLAGS_MAX 0xffff /* only 5 bits are in use */
/* how far past the minimum the front of the buffer may be discarded
 * looking for a line boundary to start the replay at */
#ifndef REPLAY_ALIGN_MAX
#define REPLAY_ALIGN_MAX (64 * 1024)
#endif
#ifndef REPLAY_MIN_SIZE
#define REPLAY_MIN_SIZE (64 * 1024)
#endif

typedef struct {
	enum {
		VT_GROUND,
		VT_ESCAPE,    /* ESC seen, possibly followed by intermediates */
		VT_CSI,
		VT_STR,       /* OSC, DCS, APC, PM or SOS string */
		VT_STR_ESC,   /* ESC inside a string, possibly a terminating ST */
		VT_PASS,      /* overlong string, passed on until its end */
		VT_PASS_ESC,
	} state;
	char seq[VT_SEQ_MAX];
	size_t len;
	bool drop;            /* the overlong sequence is left out */
} VtScanner;

typedef struct {
	void (*text)(void *data, const char *buf, size_t len);
	void (*seq)(void *data, const char *seq, size_t len);
	void *data;
} VtSink;

/* modes restored on attach, besides the alternate screen and keyboard state */
static const unsigned short tracked_modes[] = {
	1,    /* application cursor keys */
	7,    /* auto wrap */
	12,   /* blinking cursor */
	25,   /* cursor visible */
	9, 1000, 1002, 1003, 1005, 1006, 1015, 1016, /* mouse reporting */
	1004, /* focus events */
	1007, /* alternate scroll */
	2004, /* bracketed paste */
	2031, /* colour scheme updates */
	2048, /* in-band resize notifications */
};

typedef struct {
	unsigned int flags[KITTY_STACK_MAX];
	int idx;
} KittyKeyboard;

typedef struct {
	signed char dec[countof(tracked_modes)]; /* -1 unknown, 0 reset, 1 set */
	bool alt_screen;
	KittyKeyboard kitty[2];                  /* main and alternate screen */
	int modify_other_keys;
	bool keypad_application;
	int cursor_style;                        /* -1 unknown */
} TermModes;

typedef struct {
	char *buf;
	size_t start, end;      /* recorded output is buf[start, end) */
	size_t max;             /* maximum amount of recorded output, 0 disables */
	VtScanner in;           /* scans output as it is recorded */
	VtScanner out;          /* scans output as it is discarded */
	TermModes modes;        /* modes in effect at buf[start] */
} Replay;

static bool vt_is_event(const char *s, size_t len);
static bool vt_is_query(const char *s, size_t len);

/* bytes in [from, to) */
static size_t span(const char *from, const char *to) {
	return (size_t)(to - from);
}

static void vt_text(VtSink *sink, const char *buf, size_t len) {
	if (len > 0)
		sink->text(sink->data, buf, len);
}

static void vt_begin(VtScanner *s) {
	s->seq[0] = VT_ESC;
	s->len = 1;
	s->drop = false;
	s->state = VT_ESCAPE;
}

/* pass an unrecognised sequence on as plain text */
static void vt_abort(VtScanner *s, VtSink *sink) {
	vt_text(sink, s->seq, s->len);
	s->len = 0;
	s->state = VT_GROUND;
}

static void vt_complete(VtScanner *s, VtSink *sink) {
	sink->seq(sink->data, s->seq, s->len);
	s->len = 0;
	s->state = VT_GROUND;
}

/* A string ends with any ESC, not only that of its terminator. It is passed on
 * with one, as what follows may be left out: the text after that would become
 * part of the string. */
static void vt_complete_string(VtScanner *s, VtSink *sink) {
	s->seq[s->len++] = VT_ESC;
	s->seq[s->len++] = '\\';
	vt_complete(s, sink);
}

/* Follows the state machine of terminals (vt100.net/emu/dec_ansi_parser), as
 * a sequence seen differently would escape the rules of what is recorded. */
static void vt_feed(VtScanner *s, const char *buf, size_t len, VtSink *sink) {
	const char *end = buf + len;
	while (buf < end) {
		if (s->state == VT_GROUND) {
			const char *esc = memchr(buf, VT_ESC, span(buf, end));
			if (!esc) {
				vt_text(sink, buf, span(buf, end));
				return;
			}
			vt_text(sink, buf, span(buf, esc));
			buf = esc + 1;
			vt_begin(s);
			continue;
		}

		if (s->state == VT_PASS) {
			const char *p = buf;
			while (p < end && *p != '\a' && *p != VT_ESC)
				p++;
			if (!s->drop)
				vt_text(sink, buf, span(buf, p));
			buf = p;
			if (p == end)
				return;
			buf++;
			if (*p == '\a') {
				if (!s->drop)
					vt_text(sink, p, 1);
				s->state = VT_GROUND;
			} else {
				s->state = VT_PASS_ESC;
			}
			continue;
		}

		char c = *buf++;
		unsigned char u = (unsigned char)c;

		switch (s->state) {
		case VT_ESCAPE:
		case VT_CSI:
			if (c == VT_ESC) {
				/* cancels the sequence, which had no effect */
				vt_begin(s);
				break;
			}
			if ((u < 0x20 && c != VT_CAN && c != VT_SUB) || u == 0x7f) {
				/* executed at once, the sequence goes on */
				vt_text(sink, buf - 1, 1);
				break;
			}
			if (u < 0x20 || u >= 0x80) {
				if (!s->drop)
					vt_abort(s, sink);
				s->state = VT_GROUND;
				vt_text(sink, buf - 1, 1);
				break;
			}
			if (s->drop) {
				if (u >= 0x40)
					s->state = VT_GROUND;
				break;
			}
			s->seq[s->len++] = c;
			if (s->state == VT_ESCAPE) {
				if (s->len == 2 && c == '[')
					s->state = VT_CSI;
				else if (s->len == 2 && strchr("]P_^X", c))
					s->state = VT_STR;
				else if (u >= 0x30)
					vt_complete(s, sink);
				/* else an intermediate byte */
			} else if (u >= 0x40) {
				vt_complete(s, sink);
			}
			/* longer than anything of use, but may be a query */
			if (s->len == VT_SEQ_MAX)
				s->drop = true;
			break;
		case VT_STR:
			if (c == '\a') {
				s->seq[s->len++] = c;
				vt_complete(s, sink);
			} else if (c == VT_ESC) {
				s->state = VT_STR_ESC;
			} else {
				s->seq[s->len++] = c;
				/* keep room for a terminating ESC \ */
				if (s->len >= VT_SEQ_MAX - 2) {
					/* a query for many colours may be this long */
					s->drop = vt_is_event(s->seq, s->len) || vt_is_query(s->seq, s->len);
					if (!s->drop)
						vt_text(sink, s->seq, s->len);
					s->len = 0;
					s->state = VT_PASS;
				}
			}
			break;
		case VT_STR_ESC:
			if (c == '\\') {
				vt_complete_string(s, sink);
			} else {
				vt_complete_string(s, sink);
				vt_begin(s);
				buf--;
			}
			break;
		case VT_PASS_ESC:
			if (!s->drop)
				vt_text(sink, "\033\\", 2);
			if (c == '\\') {
				s->state = VT_GROUND;
			} else {
				vt_begin(s);
				buf--;
			}
			break;
		default:
			break;
		}
	}
}

/* Bytes of a sequence still being scanned, as they arrived. The start of an
 * overlong string is not known any more. If a terminal was not sent it either
 * (sent is false, or the string is left out) it gets that of an
 * unknown one, for the rest not to be shown as text. */
static size_t vt_pending(const VtScanner *s, bool sent, char *buf, size_t size) {
	size_t len = 0;
	if ((s->state == VT_PASS || s->state == VT_PASS_ESC) && (s->drop || !sent))
		len = (size_t)snprintf(buf, size, VT_UNKNOWN_STRING);
	if (s->state == VT_PASS_ESC) {
		buf[len++] = VT_ESC;
	} else if (s->state != VT_GROUND && s->state != VT_PASS && s->len + 1 <= size) {
		memcpy(buf, s->seq, s->len);
		len = s->len;
		if (s->state == VT_STR_ESC)
			buf[len++] = VT_ESC;
	}
	return len;
}

/* the private parameter prefix of a CSI sequence, if any */
static char csi_prefix(const char *s, size_t len) {
	return len > 3 && strchr("<=>?", s[2]) ? s[2] : 0;
}

/* the intermediate byte of a CSI sequence, if any */
static char csi_intermediate(const char *s, size_t len) {
	return len > 3 && s[len-2] >= 0x20 && s[len-2] <= 0x2f ? s[len-2] : 0;
}

/* parameters of a CSI sequence, sub parameters ignored, missing ones are 0.
 * Any program (or a binary file shown by accident) can print any number of
 * digits: values stop growing long before they overflow, as a negative one
 * would index outside of the kitty keyboard stack. */
static int csi_params(const char *s, size_t len, int *params, int max) {
	const char *p = s + 2, *end = s + len - 1;
	int n = 0;
	if (csi_prefix(s, len))
		p++;
	if (p >= end || *p < '0' || *p > ';')
		return 0;
	while (p < end && n < max) {
		int v = 0;
		for (; p < end && *p >= '0' && *p <= '9'; p++) {
			if (v < 100000)
				v = v * 10 + (*p - '0');
		}
		params[n++] = v;
		while (p < end && *p != ';')
			p++;
		if (p < end)
			p++;
	}
	return n;
}

static bool vt_is_query(const char *s, size_t len) {
	if (len < 2)
		return false;
	switch (s[1]) {
	case 'Z': /* DECID */
		return len == 2;
	case '[': {
		char final = s[len-1], prefix = csi_prefix(s, len);
		char inter = csi_intermediate(s, len);
		if (inter)
			return inter == '$' && final == 'p'; /* DECRQM */
		switch (final) {
		case 'c': /* device attributes */
			return true;
		case 'n': /* device status reports */
			return prefix == 0 || prefix == '?';
		case 'u': /* kitty keyboard flags */
		case 'm': /* XTQMODKEYS */
		case 'S': /* XTSMGRAPHICS */
			return prefix == '?';
		case 'q': /* XTVERSION */
			return prefix == '>';
		case 't': { /* window reports */
			int p[1];
			if (prefix || csi_params(s, len, p, 1) != 1)
				return false;
			return p[0] == 11 || p[0] == 13 || p[0] == 14 || p[0] == 15 ||
			       p[0] == 16 || (p[0] >= 18 && p[0] <= 21);
		}
		}
		return false;
	}
	case ']': { /* colour and clipboard queries have ? in place of a value */
		const char *p = s + 2, *end = s + len - (s[len-1] == '\a' ? 1 : 2);
		while (p < end) {
			const char *f = memchr(p, ';', span(p, end));
			if (!f)
				f = end;
			if (f - p == 1 && *p == '?')
				return true;
			p = f + 1;
		}
		return false;
	}
	case 'P': /* XTGETTCAP and DECRQSS */
		return len > 3 && (s[2] == '+' || s[2] == '$') && s[3] == 'q';
	case '_': { /* kitty graphics protocol query: a=q */
		if (len < 3 || s[2] != 'G')
			return false;
		const char *p = s + 3, *end = s + len;
		const char *semi = memchr(p, ';', span(p, end));
		if (semi)
			end = semi;
		while (p < end) {
			const char *f = memchr(p, ',', span(p, end));
			if (!f)
				f = end;
			if (f - p == 3 && !memcmp(p, "a=q", 3))
				return true;
			p = f + 1;
		}
		return false;
	}
	}
	return false;
}

/* whether an OSC, which may not be complete, does something only once */
static bool vt_is_event(const char *s, size_t len) {
	static const char *events[] = {
		"52;",   /* clipboard */
		"9;",    /* notification (iTerm2) */
		"99;",   /* notification (kitty) */
		"777;",  /* notification (urxvt) */
	};
	if (len < 2 || s[1] != ']')
		return false;
	/* the progress bar uses 9 as well, but is a state */
	if (len > 5 && !memcmp(s + 2, "9;4;", 4))
		return false;
	for (size_t i = 0; i < countof(events); i++) {
		size_t n = strlen(events[i]);
		if (len >= 2 + n && !memcmp(s + 2, events[i], n))
			return true;
	}
	return false;
}

static void modes_init(TermModes *m) {
	memset(m, 0, sizeof *m);
	memset(m->dec, -1, sizeof m->dec);
	m->cursor_style = -1;
}

static void kitty_push(KittyKeyboard *k, unsigned int flags) {
	if (k->idx + 1 >= KITTY_STACK_MAX) {
		/* a full stack drops its oldest entry */
		memmove(k->flags, k->flags + 1, (KITTY_STACK_MAX - 1) * sizeof k->flags[0]);
	} else {
		k->idx++;
	}
	k->flags[k->idx] = flags;
}

static void kitty_pop(KittyKeyboard *k, int n) {
	if (n >= k->idx)
		memset(k, 0, sizeof *k);
	else
		k->idx -= n;
}

static void modes_text(void *data, const char *buf, size_t len) {
	/* only sequences change modes */
}

static void modes_seq(void *data, const char *s, size_t len) {
	TermModes *m = data;
	if (len == 2) {
		if (s[1] == '=')
			m->keypad_application = true;
		else if (s[1] == '>')
			m->keypad_application = false;
		else if (s[1] == 'c') /* full reset */
			modes_init(m);
		return;
	}
	if (s[1] != '[')
		return;

	char final = s[len-1], prefix = csi_prefix(s, len);
	char inter = csi_intermediate(s, len);
	int p[16];
	int n = csi_params(s, len, p, countof(p));

	if (inter) {
		if (inter == ' ' && final == 'q')
			m->cursor_style = n ? p[0] : 0;
		return;
	}

	if (prefix == '?' && (final == 'h' || final == 'l')) {
		bool set = final == 'h';
		for (int i = 0; i < n; i++) {
			if (p[i] == 47 || p[i] == 1047 || p[i] == 1049) {
				m->alt_screen = set;
				continue;
			}
			for (size_t j = 0; j < countof(tracked_modes); j++) {
				if (tracked_modes[j] == p[i])
					m->dec[j] = set;
			}
		}
	} else if (prefix == '>' && final == 'm') { /* XTMODKEYS */
		if (n == 0)
			m->modify_other_keys = 0;
		else if (p[0] == 4)
			m->modify_other_keys = n > 1 ? p[1] : 0;
	} else if (prefix == '>' && final == 'n') {
		if (n > 0 && p[0] == 4)
			m->modify_other_keys = 0;
	} else if (final == 'u' && prefix) { /* kitty keyboard protocol */
		KittyKeyboard *k = &m->kitty[m->alt_screen];
		unsigned int flags = n ? p[0] & KITTY_FLAGS_MAX : 0;
		switch (prefix) {
		case '>':
			kitty_push(k, flags);
			break;
		case '<':
			kitty_pop(k, n && p[0] ? p[0] : 1);
			break;
		case '=':
			switch (n > 1 && p[1] ? p[1] : 1) {
			case 1:
				k->flags[k->idx] = flags;
				break;
			case 2:
				k->flags[k->idx] |= flags;
				break;
			case 3:
				k->flags[k->idx] &= ~flags;
				break;
			}
			break;
		}
	}
}

#define APPEND(...) do { \
		int r = snprintf(buf + len, size - len, __VA_ARGS__); \
		if (r > 0) \
			len = (size_t)r < size - len ? len + (size_t)r : size - 1; \
	} while (0)

static size_t kitty_restore_sequence(const KittyKeyboard *k, char *buf, size_t size) {
	size_t len = 0;
	if (k->flags[0])
		APPEND("\033[=%u;1u", k->flags[0]);
	for (int i = 1; i <= k->idx; i++)
		APPEND("\033[>%uu", k->flags[i]);
	return len;
}

/* sequences which put a terminal in its initial state into the given modes */
static size_t modes_restore_sequence(const TermModes *m, char *buf, size_t size) {
	size_t len = 0;
	for (size_t i = 0; i < countof(tracked_modes); i++) {
		if (m->dec[i] != -1)
			APPEND("\033[?%d%c", tracked_modes[i], m->dec[i] ? 'h' : 'l');
	}
	if (m->modify_other_keys)
		APPEND("\033[>4;%dm", m->modify_other_keys);
	if (m->keypad_application)
		APPEND("\033=");
	if (m->cursor_style >= 0)
		APPEND("\033[%d q", m->cursor_style);
	/* flags left on the alternate screen are back when it is next entered */
	if (!m->alt_screen && (m->kitty[1].idx || m->kitty[1].flags[0])) {
		APPEND("\033[?1049h");
		len += kitty_restore_sequence(&m->kitty[1], buf + len, size - len);
		APPEND("\033[?1049l");
	}
	len += kitty_restore_sequence(&m->kitty[0], buf + len, size - len);
	if (m->alt_screen) {
		APPEND("\033[?1049h");
		len += kitty_restore_sequence(&m->kitty[1], buf + len, size - len);
	}
	return len;
}

#undef APPEND

static void replay_init(Replay *r, size_t max) {
	memset(r, 0, sizeof *r);
	if (max > 0 && max < REPLAY_MIN_SIZE)
		max = REPLAY_MIN_SIZE;
	r->max = max;
	modes_init(&r->modes);
}

static void replay_scan_discarded(Replay *r, const char *buf, size_t len) {
	VtSink sink = { modes_text, modes_seq, &r->modes };
	vt_feed(&r->out, buf, len, &sink);
}

/* discard at least n bytes from the front, extended to the start of a line
 * outside of any escape sequence so that the replay starts cleanly */
static void replay_discard(Replay *r, size_t n) {
	const char *p = r->buf + r->start;
	size_t avail = r->end - r->start;
	size_t cut = n;
	if (cut > avail)
		cut = avail;
	size_t limit = cut + REPLAY_ALIGN_MAX < avail ? cut + REPLAY_ALIGN_MAX : avail;
	if (cut > 0 && cut < limit) {
		const char *nl = memchr(p + cut - 1, '\n', limit - cut + 1);
		if (nl)
			cut = span(p, nl) + 1;
	}
	replay_scan_discarded(r, p, cut);
	while (cut < avail && (r->out.state != VT_GROUND || ((unsigned char)p[cut] & 0xc0) == 0x80)) {
		replay_scan_discarded(r, p + cut, 1);
		cut++;
	}
	r->start += cut;
}

static void replay_record(void *data, const char *buf, size_t len) {
	Replay *r = data;
	/* no memory for the record: the output counts as discarded from it, so
	 * that at least the modes it sets are known */
	if (!r->buf) {
		replay_scan_discarded(r, buf, len);
		return;
	}
	while (len > 0) {
		size_t n = len < r->max / 4 ? len : r->max / 4;
		if (r->end + n > 2 * r->max) {
			memmove(r->buf, r->buf + r->start, r->end - r->start);
			r->end -= r->start;
			r->start = 0;
		}
		memcpy(r->buf + r->end, buf, n);
		r->end += n;
		if (r->end - r->start > r->max)
			replay_discard(r, r->end - r->start - r->max);
		buf += n;
		len -= n;
	}
}

/* text without the bell; in an overlong string the same byte is its end */
static void replay_record_text(void *data, const char *buf, size_t len) {
	Replay *r = data;
	const char *bel;
	while (r->in.state != VT_PASS && (bel = memchr(buf, '\a', len))) {
		replay_record(r, buf, span(buf, bel));
		len -= span(buf, bel) + 1;
		buf = bel + 1;
	}
	replay_record(r, buf, len);
}

static void replay_record_seq(void *data, const char *seq, size_t len) {
	if (!vt_is_query(seq, len) && !vt_is_event(seq, len))
		replay_record(data, seq, len);
}

static void replay_write(Replay *r, const char *buf, size_t len) {
	if (r->max == 0)
		return;
	if (!r->buf)
		r->buf = malloc(2 * r->max);
	VtSink sink = { replay_record_text, replay_record_seq, r };
	vt_feed(&r->in, buf, len, &sink);
}
