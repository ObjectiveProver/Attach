/*
 * Copyright (c) 2026 Jaime Hernandez
 * ISC license, see LICENSE.
 *
 * Fuzzing of the code which takes bytes from others: programs in a session,
 * the terminal, and the other end of a socket. Each target feeds it one input
 * and checks rules which must hold for any, see CHECK. Memory errors and
 * undefined behaviour are found by the sanitizers it is built with.
 *
 * With TARGET defined this is a libFuzzer program for that target (make fuzz).
 * Without, it runs the inputs kept in fuzz/corpus once (make test-corpus):
 *   fuzz corpus-folder
 */
#define main attach_main
/* small, so that short inputs already overflow the record of output */
#define REPLAY_MIN_SIZE 64
#define REPLAY_ALIGN_MAX 64
int main(int argc, char *argv[]);
#include "../attach.c"
#undef main

#define INPUT_MAX 4096

#define CHECK(rule) do { \
		if (!(rule)) { \
			fprintf(stderr, "%s:%d: broken rule: %s\n", __FILE__, __LINE__, #rule); \
			abort(); \
		} \
	} while (0)

/* The first byte of an input decides how the rest is cut in pieces, as what
 * arrives in one read or several must make no difference. */
static uint32_t rng;

static size_t piece(size_t left) {
	rng ^= rng << 13;
	rng ^= rng >> 17;
	rng ^= rng << 5;
	size_t n = 1 + (rng >> 8) % (rng & 1 ? 4 : 200);
	return n < left ? n : left;
}

static void seed(const uint8_t **data, size_t *len) {
	rng = 0x9e3779b9u ^ (*len ? **data : 0);
	if (*len) {
		++*data;
		--*len;
	}
	if (*len > INPUT_MAX)
		*len = INPUT_MAX;
}

static void check_modes(const TermModes *m) {
	for (int i = 0; i < 2; i++)
		CHECK(m->kitty[i].idx >= 0 && m->kitty[i].idx < KITTY_STACK_MAX);
}

/* same effect on a terminal: entries above the top of a stack have none */
static bool same_modes(const TermModes *a, const TermModes *b) {
	for (int i = 0; i < 2; i++) {
		if (a->kitty[i].idx != b->kitty[i].idx ||
		    memcmp(a->kitty[i].flags, b->kitty[i].flags,
		           ((size_t)a->kitty[i].idx + 1) * sizeof a->kitty[i].flags[0]))
			return false;
	}
	return !memcmp(a->dec, b->dec, sizeof a->dec) && a->alt_screen == b->alt_screen &&
	       a->modify_other_keys == b->modify_other_keys &&
	       a->keypad_application == b->keypad_application && a->cursor_style == b->cursor_style;
}

/* what a scanner reports, texts joined as where they are cut has no meaning */
typedef struct {
	char buf[4 * INPUT_MAX];
	size_t len;
	TermModes modes;
} Log;

static void log_text(void *data, const char *buf, size_t len) {
	Log *l = data;
	CHECK(l->len + len <= sizeof l->buf);
	memcpy(l->buf + l->len, buf, len);
	l->len += len;
}

static void log_seq(void *data, const char *seq, size_t len) {
	Log *l = data;
	CHECK(len >= 2 && len <= VT_SEQ_MAX && seq[0] == VT_ESC);
	log_text(l, "<", 1);
	log_text(l, seq, len);
	log_text(l, ">", 1);
	modes_seq(&l->modes, seq, len);
	check_modes(&l->modes);
}

static void scan(VtScanner *s, Log *l, const char *buf, size_t len, bool pieces) {
	VtSink sink = { log_text, log_seq, l };
	while (len > 0) {
		size_t n = pieces ? piece(len) : len;
		vt_feed(s, buf, n, &sink);
		buf += n;
		len -= n;
	}
}

static void log_init(VtScanner *s, Log *l) {
	memset(s, 0, sizeof *s);
	l->len = 0;
	modes_init(&l->modes);
}

/* the scanner of output and the modes it tracks */
static void fuzz_scanner(const uint8_t *data, size_t len) {
	static VtScanner whole, cut;
	static Log a, b;
	char buf[4096], pending[2][1024];
	seed(&data, &len);

	log_init(&whole, &a);
	log_init(&cut, &b);
	scan(&whole, &a, (const char *)data, len, false);
	scan(&cut, &b, (const char *)data, len, true);
	CHECK(a.len == b.len && !memcmp(a.buf, b.buf, a.len));
	CHECK(same_modes(&a.modes, &b.modes));
	CHECK(whole.state == cut.state);
	size_t n = vt_pending(&whole, true, pending[0], sizeof pending[0]);
	CHECK(n == vt_pending(&cut, true, pending[1], sizeof pending[1]));
	CHECK(!memcmp(pending[0], pending[1], n));

	/* the modes sent to a new client are those tracked */
	n = modes_restore_sequence(&a.modes, buf, sizeof buf);
	CHECK(n < sizeof(buf) - 1);
	log_init(&cut, &b);
	scan(&cut, &b, buf, n, false);
	CHECK(cut.state == VT_GROUND && same_modes(&a.modes, &b.modes));
}

/* What terminals answer, or do once more, in the simplest forms. On purpose
 * not vt_is_query and vt_is_event, which the rule is there to check. */
static bool terminal_reacts(const char *seq, size_t len) {
	static const char *forms[] = {
		"\033Z", "\033[c", "\033[0c", "\033[>c", "\033[=c", "\033[5n", "\033[6n",
		"\033[?6n", "\033[?u", "\033[?4m", "\033[>q", "\033[>0q", "\033[14t",
		"\033[18t", "\033[21t", "\033[?2026$p", "\033[4$p", "\033]11;?\a",
		"\033]4;1;?\033\\", "\033]52;c;?\a", "\033]52;c;\a", "\033]777;\a",
		"\033]9;\a", "\033P+q\033\\", "\033P$q\033\\", "\033_Ga=q;\033\\",
	};
	for (size_t i = 0; i < countof(forms); i++) {
		if (strlen(forms[i]) == len && !memcmp(forms[i], seq, len))
			return true;
	}
	return false;
}

static void replay_seq(void *data, const char *seq, size_t len) {
	const size_t n = strlen(VT_UNKNOWN_STRING);
	if (len > n && !memcmp(seq, VT_UNKNOWN_STRING, n))
		return; /* whatever follows is ignored */
	CHECK(!terminal_reacts(seq, len));
	CHECK(!vt_is_query(seq, len));
	CHECK(!vt_is_event(seq, len));
	modes_seq(data, seq, len);
}

/* the record of output, past its size */
static void fuzz_replay(const uint8_t *data, size_t len) {
	Replay all, r;
	static VtScanner s;
	static Log live;
	TermModes modes;
	VtSink sink = { modes_text, replay_seq, &modes };
	seed(&data, &len);
	replay_init(&all, 2 * INPUT_MAX);
	replay_init(&r, 256);

	replay_write(&all, (const char *)data, len);
	/* a client attaches after this many bytes */
	size_t attach = len ? rng % len : 0;
	bool attached = false;
	static VtScanner late;
	TermModes late_modes;
	VtSink late_sink = { modes_text, modes_seq, &late_modes };
	for (size_t i = 0, n; i < len; i += n) {
		if (!attached && i >= attach) {
			char pending[1024];
			attached = true;
			memset(&late, 0, sizeof late);
			late_modes = r.modes;
			vt_feed(&late, pending, vt_pending(&r.out, false, pending, sizeof pending), &late_sink);
			if (r.buf)
				vt_feed(&late, r.buf + r.start, r.end - r.start, &late_sink);
			vt_feed(&late, pending, vt_pending(&r.in, true, pending, sizeof pending), &late_sink);
			/* the rest of a sequence is not shown as text */
			CHECK((late.state == VT_GROUND) == (r.in.state == VT_GROUND));
			attach = i;
		}
		n = piece(len - i);
		replay_write(&r, (const char *)data + i, n);
		CHECK(r.start <= r.end && r.end <= 2 * r.max && r.end - r.start <= r.max);
		check_modes(&r.modes);
	}
	CHECK(all.start == 0);
	if (len > 0) {
		/* the last part of all the output */
		size_t kept = r.end - r.start;
		CHECK(kept <= all.end);
		CHECK(!memcmp(r.buf + r.start, all.buf + all.end - kept, kept));

		/* a terminal shown the replay is in the state of one which
		 * was there from the start */
		log_init(&s, &live);
		scan(&s, &live, (const char *)data, len, false);
		memset(&s, 0, sizeof s);
		modes = r.modes;
		char pending[1024];
		vt_feed(&s, pending, vt_pending(&r.out, false, pending, sizeof pending), &sink);
		vt_feed(&s, r.buf + r.start, kept, &sink);
		CHECK(!((s.state == VT_PASS || s.state == VT_PASS_ESC) && s.drop));
		CHECK(same_modes(&modes, &live.modes));

		/* also when it sees the rest live, from inside a sequence */
		if (attached) {
			vt_feed(&late, (const char *)data + attach, len - attach, &late_sink);
			CHECK(same_modes(&late_modes, &live.modes));
		}
	}
	free(all.buf);
	free(r.buf);
}

/* the search for the detach key in what is typed */
static void fuzz_input(const uint8_t *data, size_t len) {
	const char *buf = (const char *)data;
	seed(&data, &len);
	buf = (const char *)data;

	/* as much as one read returns at most */
	if (len > sizeof(((Packet *)0)->u.msg))
		len = sizeof(((Packet *)0)->u.msg);
	memset(&client_input, 0, sizeof client_input);
	ssize_t whole = client_find_detach_key(buf, len);
	CHECK(whole >= -1 && whole < (ssize_t)len + !len);

	memset(&client_input, 0, sizeof client_input);
	ssize_t cut = -1;
	size_t start = 0;
	for (size_t n; start < len; start += n) {
		n = piece(len - start);
		if ((cut = client_find_detach_key(buf + start, n)) != -1) {
			CHECK(cut >= 0 && cut < (ssize_t)n);
			break;
		}
	}
	CHECK((whole == -1) == (cut == -1));
	/* what came before the key is passed on, but not the key */
	if (cut != -1)
		CHECK(start + (size_t)cut == ((size_t)whole > start ? (size_t)whole : start));
}

/* packets through queues and sockets which take a part at a time */
static void fuzz_packets(const uint8_t *data, size_t len) {
	int fd[2], small = 1;
	Queue q = { 0 };
	Packet pkt;
	PacketReader *in = calloc(1, sizeof *in);
	static struct { uint32_t type, len; uint8_t fill; } sent[INPUT_MAX];
	size_t nsent = 0, nrecv = 0, total = 0;
	seed(&data, &len);
	bool raw = len && data[0] & 1;

	CHECK(in && socketpair(AF_UNIX, SOCK_STREAM, 0, fd) == 0);
	setsockopt(fd[0], SOL_SOCKET, SO_SNDBUF, &small, sizeof small);
	set_non_blocking(fd[0]);
	set_non_blocking(fd[1]);

	if (raw) {
		/* anything at all: no more is read than there is room for */
		if (write(fd[0], data, len) > 0) {
			enum PacketStatus status;
			while ((status = recv_packet(fd[1], in)) == PACKET_READY)
				CHECK(in->pkt.len <= sizeof in->pkt.u.msg);
			CHECK(in->len <= sizeof in->pkt);
		}
		goto out;
	}

	for (size_t i = 0; i + 4 <= len || queue_len(&q) > 0 || nrecv < nsent;) {
		if (i + 4 <= len && total < 64 * 1024) {
			pkt.type = data[i] % (MSG_REPLAY + 1);
			pkt.len = (data[i+1] | (uint32_t)data[i+2] << 8) % ((uint32_t)sizeof(pkt.u.msg) + 1);
			memset(pkt.u.msg, data[i+3], pkt.len);
			CHECK(queue_add(&q, (char *)&pkt, packet_size(&pkt)));
			sent[nsent].type = pkt.type;
			sent[nsent].len = pkt.len;
			sent[nsent++].fill = data[i+3];
			total += packet_size(&pkt);
			i += 4;
		} else {
			len = 0;
		}
		CHECK(q.start <= q.end && q.end <= q.size);
		if (i + 4 > len || data[i] & 0x40)
			CHECK(queue_flush(&q, fd[0]));
		if (i + 4 > len || data[i] & 0x80) {
			enum PacketStatus status;
			while ((status = recv_packet(fd[1], in)) == PACKET_READY) {
				CHECK(nrecv < nsent);
				CHECK(in->pkt.type == sent[nrecv].type && in->pkt.len == sent[nrecv].len);
				for (size_t j = 0; j < in->pkt.len; j++)
					CHECK((uint8_t)in->pkt.u.msg[j] == sent[nrecv].fill);
				nrecv++;
			}
			CHECK(status == PACKET_PARTIAL);
		}
	}
	/* the other end is gone */
	close(fd[0]);
	fd[0] = -1;
	CHECK(recv_packet(fd[1], in) == PACKET_ERROR);
out:
	if (fd[0] != -1)
		close(fd[0]);
	close(fd[1]);
	queue_clear(&q);
	free(in);
}

#ifdef TARGET

int LLVMFuzzerTestOneInput(const uint8_t *data, size_t len) {
	TARGET(data, len);
	return 0;
}

#else

int main(int argc, char *argv[]) {
	static const struct {
		const char *name;
		void (*run)(const uint8_t *data, size_t len);
	} targets[] = {
		{ "scanner", fuzz_scanner },
		{ "replay",  fuzz_replay  },
		{ "input",   fuzz_input   },
		{ "packets", fuzz_packets },
	};
	static uint8_t data[64 * 1024];

	if (argc != 2) {
		fprintf(stderr, "usage: %s corpus-folder\n", argv[0]);
		return 1;
	}
	for (size_t i = 0; i < countof(targets); i++) {
		char path[PATH_MAX];
		struct dirent *d;
		size_t count = 0;
		snprintf(path, sizeof path, "%s/%s", argv[1], targets[i].name);
		DIR *dir = opendir(path);
		if (!dir)
			die(path);
		while ((d = readdir(dir))) {
			if (d->d_name[0] == '.')
				continue;
			snprintf(path, sizeof path, "%s/%s/%s", argv[1], targets[i].name, d->d_name);
			FILE *f = fopen(path, "rb");
			if (!f)
				die(path);
			size_t len = fread(data, 1, sizeof data, f);
			fclose(f);
			targets[i].run(data, len);
			count++;
		}
		closedir(dir);
		printf("%s: %zu inputs OK\n", targets[i].name, count);
		fflush(stdout);
		if (count == 0)
			return 1;
	}
	return 0;
}

#endif
