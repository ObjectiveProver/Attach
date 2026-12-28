static void client_sigwinch_handler(int sig) {
	client.need_resize = true;
}

static volatile sig_atomic_t client_terminated;

/* Leaves as the detach key does, to not leave the terminal in raw mode. The
 * terminal may be gone and accept no output though: the alarm ends it then. */
static void client_sigterm_handler(int sig) {
	client_terminated = true;
	alarm(3);
}

/* The server may not take input as fast as it comes, and must not be waited
 * for: it may itself wait for this client to take output. Past this many
 * queued bytes the terminal is not read. */
#define CLIENT_INPUT_QUEUE_MAX (64 * 1024)
/* how long after the detach key the input typed before it may take to reach
 * the server */
#define CLIENT_DETACH_TIMEOUT_MS 1000

static bool client_flush(void) {
	if (queue_flush(&client.out, server.socket))
		return true;
	debug("client-send: FAILED\n");
	server.running = false;
	return false;
}

/* sends pkt, or queues what the server does not accept yet */
static bool client_send_packet(Packet *pkt) {
	print_packet("client-send:", pkt);
	size_t len = packet_size(pkt);
	if (queue_write(&client.out, server.socket, (char *)pkt, len) == (ssize_t)len)
		return true;
	debug("client-send: FAILED\n");
	server.running = false;
	return false;
}

static bool client_send_empty(uint32_t type) {
	Packet pkt = { .type = type, .len = 0 };
	return client_send_packet(&pkt);
}

/* waits until all is sent, but not beyond the time due, see now_ms */
static void client_drain_queue(int64_t due) {
	while (server.running && queue_len(&client.out) > 0) {
		int64_t left = due - now_ms();
		struct pollfd pfd = { .fd = server.socket, .events = POLLOUT };
		if (left <= 0 || (poll(&pfd, 1, (int)left) == -1 && errno != EINTR))
			break;
		client_flush();
	}
}

/* all that was typed before still reaches the server, if it takes it */
static void client_detach(void) {
	client_send_empty(MSG_DETACH);
	client_drain_queue(now_ms() + CLIENT_DETACH_TIMEOUT_MS);
	close(server.socket);
}

/* Returns the next packet, valid until the next call, or NULL if it is not
 * complete yet or the connection is lost, which ends the main loop. */
static Packet *client_recv_packet(void) {
	switch (recv_packet(server.socket, &client.in)) {
	case PACKET_READY:
		print_packet("client-recv:", &client.in.pkt);
		return &client.in.pkt;
	case PACKET_PARTIAL:
		return NULL;
	case PACKET_ERROR:
		break;
	}
	debug("client-recv: FAILED\n");
	server.running = false;
	return NULL;
}

/* Essential, and kept in sync with two copies: sessionEndReset in
 * picker/hosts.go, compared by its tests, and testsuite.sh.
 *
 * Undo what the application may have changed in the terminal, so the shell
 * the client returns to is not left with e.g. the kitty keyboard protocol or
 * mouse reporting enabled. Kitty keyboard flags are kept per screen, so they
 * are reset on both sides of leaving the alternate screen. Leaving it when
 * it is not in use would move the cursor, as resetting the scroll region
 * does, which is why the cursor is saved around that. */
#define TERMINAL_RESET_ALT_SCREEN \
	"\033[<99u\033[=0;1u"            /* kitty keyboard protocol */ \
	"\033[?1049l"                    /* alternate screen */
#define TERMINAL_RESET_MODES \
	"\0337\033[r\0338"               /* scroll region */ \
	"\033[<99u\033[=0;1u"            /* kitty keyboard protocol */ \
	"\033[>4;0m"                     /* xterm modifyOtherKeys */ \
	"\033[?1l\033>"                  /* cursor and keypad keys */ \
	"\033[?9l\033[?1000l\033[?1002l\033[?1003l" /* mouse reporting */ \
	"\033[?1005l\033[?1006l\033[?1015l\033[?1016l" \
	"\033[?1004l"                    /* focus events */ \
	"\033[?2004l"                    /* bracketed paste */ \
	"\033[?2026l"                    /* synchronized output */ \
	"\033[?2031l\033[?2048l"         /* colour scheme and resize reports */ \
	"\033[?7h\033[?25h\033[0 q\033[0m" /* wrapping, cursor, attributes */
#define TERMINAL_RESET \
	TERMINAL_RESET_MODES \
	"\033[23;0t"                     /* pop window and icon title */

/* The window and icon titles are pushed onto the terminal's title stack on
 * attach and popped on detach, so the title the application set does not
 * stay. Terminals without a title stack ignore both.
 *
 * The replay assumes a terminal in its initial state, but a client which
 * lost its connection (the laptop went to sleep, the network dropped) never
 * reset it: the terminal still has the modes of the session it showed, such
 * as mouse reporting, modifyOtherKeys or kitty keyboard flags, and the shell
 * or program now attached would get mouse reports or Ctrl+C as escape
 * sequences. So the same reset is done on attach. Stale kitty keyboard flags
 * may also wait on the alternate screen, where only the next program that
 * enters it would get them, so that screen is entered to reset them. This
 * is done whichever screen is in use, so the cursor is saved and restored
 * with the main screen. The replay clears the screen afterwards. */
#define TERMINAL_SETUP \
	"\033[22;0t"                     /* push window and icon title */ \
	"\033[?1049h\033[<99u\033[=0;1u" /* alternate screen keyboard */ \
	"\033[?1049l"                    /* back to the main screen */ \
	TERMINAL_RESET_MODES

/* how long to wait for the terminal to answer when the client exits */
#define TERMINAL_DRAIN_TIMEOUT_MS 1000

static bool terminal_setup;

/* the modes the application has set, to know whether it is on the
 * alternate screen */
static VtScanner client_vt;
static TermModes client_modes;

static size_t client_parse_csi(const char *buf, size_t len, unsigned int params[3][2],
                               int *nparams, char *prefix, char *final);

/* Not with printf and the like, which lose what they were writing when a
 * signal arrives. */
static void client_print(const char *s) {
	write_all(STDOUT_FILENO, s, strlen(s));
}

static void client_set_terminal(int action, const struct termios *term) {
	while (tcsetattr(STDIN_FILENO, action, term) == -1 && errno == EINTR);
}

/* Essential, as without it the shell gets the answers and reports below as
 * if they were typed.
 *
 * Asks the terminal for the cursor position and its device attributes, and
 * reads its input until the answer to the latter. Terminals answer in order,
 * so this also consumes replies to queries the application made, and mouse
 * or focus reports sent before TERMINAL_RESET took effect, which would
 * otherwise reach the shell as typed input. A device attributes answer
 * before any cursor position belongs to the application. Returns the cursor
 * column, 0 if it is not known. */
static unsigned int client_drain_terminal(void) {
	char buf[512];
	size_t len = 0;
	unsigned int col = 0;

	client_print("\033[6n\033[c");
	int64_t due = now_ms() + TERMINAL_DRAIN_TIMEOUT_MS;

	for (;;) {
		int64_t left = due - now_ms();
		if (left <= 0)
			return col;
		struct pollfd pfd = { .fd = STDIN_FILENO, .events = POLLIN };
		int r = poll(&pfd, 1, (int)left);
		if (r == -1 && errno == EINTR)
			continue;
		if (r <= 0)
			return col;
		ssize_t n = read(STDIN_FILENO, buf + len, sizeof(buf) - len);
		if (n == -1 && (errno == EINTR || errno == EAGAIN))
			continue;
		if (n <= 0)
			return col;
		len += (size_t)n;

		/* everything but the start of an answer split across reads
		 * is discarded */
		size_t i = 0;
		while (i < len) {
			if (buf[i] != '\033' || (i + 1 < len && buf[i+1] != '[')) {
				i++;
				continue;
			}
			if (i + 1 == len)
				break;
			unsigned int p[3][2];
			int np;
			char prefix, final;
			size_t seqlen = client_parse_csi(buf + i, len - i, p, &np, &prefix, &final);
			if (!seqlen) {
				if (len - i < 32)
					break; /* incomplete, wait for the rest */
				i++;       /* malformed */
				continue;
			}
			if (!prefix && final == 'R' && np == 2)
				col = p[1][0];
			else if (prefix == '?' && final == 'c' && col)
				return col;
			i += seqlen;
		}
		memmove(buf, buf + i, len - i);
		len -= i;
	}
}

static void client_restore_terminal(void) {
	if (!has_term || !terminal_setup)
		return;
	terminal_setup = false;
	client_print(client_modes.alt_screen ? TERMINAL_RESET_ALT_SCREEN TERMINAL_RESET : TERMINAL_RESET);
	unsigned int col = isatty(STDOUT_FILENO) ? client_drain_terminal() : 0;
	client_set_terminal(TCSAFLUSH, &orig_term);
	/* the shell continues on a line of its own, without what an
	 * application may have left below the cursor */
	if (col != 1)
		client_print("\r\n");
	if (col)
		client_print("\033[J");
}

/* A bug in the client (see CFLAGS_STATIC in the Makefile) does not leave the
 * terminal in raw mode. Nothing but system calls is safe here. */
static void client_crash_handler(int sig) {
	/* the default action is back, see SA_RESETHAND, and ends the client
	 * when the signal is raised again */
	if (terminal_setup) {
		static const char reset[] = TERMINAL_RESET_ALT_SCREEN TERMINAL_RESET "\r\n";
		if (write(STDOUT_FILENO, reset, sizeof(reset) - 1) == -1) {
			/* nothing else to try */
		}
		tcsetattr(STDIN_FILENO, TCSANOW, &orig_term);
	}
	raise(sig);
}

static void client_setup_terminal(void) {
	static bool registered;
	if (!has_term)
		return;
	if (!registered) {
		atexit(client_restore_terminal);
		registered = true;
	}
	terminal_setup = true;
	client_print(TERMINAL_SETUP);

	cur_term = orig_term;
	cur_term.c_iflag &= (tcflag_t)~(IGNBRK|BRKINT|PARMRK|ISTRIP|INLCR|IGNCR|ICRNL|IXON|IXOFF);
	cur_term.c_oflag &= (tcflag_t)~(OPOST);
	cur_term.c_lflag &= (tcflag_t)~(ECHO|ECHONL|ICANON|ISIG|IEXTEN);
	cur_term.c_cflag &= (tcflag_t)~(CSIZE|PARENB);
	cur_term.c_cflag |= CS8;
	cur_term.c_cc[VLNEXT] = _POSIX_VDISABLE;
	cur_term.c_cc[VMIN] = 1;
	cur_term.c_cc[VTIME] = 0;
	client_set_terminal(TCSANOW, &cur_term);
}

/* Parses the CSI sequence at buf, which starts with ESC [. Returns its length,
 * or 0 if it is incomplete or malformed. Up to 3 parameters are stored in
 * params, each with up to 2 colon separated sub parameters, missing ones 0. */
static size_t client_parse_csi(const char *buf, size_t len, unsigned int params[3][2],
                               int *nparams, char *prefix, char *final) {
	size_t i = 2;
	int n = 0, sub = 0;
	memset(params, 0, 3 * sizeof params[0]);
	*prefix = 0;
	if (i < len && buf[i] && strchr("<=>?", buf[i]))
		*prefix = buf[i++];
	for (; i < len; i++) {
		char c = buf[i];
		if (c >= '0' && c <= '9') {
			if (n == 0)
				n = 1;
			if (n <= 3 && sub < 2)
				params[n-1][sub] = params[n-1][sub] * 10 + (unsigned int)(c - '0');
		} else if (c == ':') {
			if (n == 0)
				n = 1;
			sub++;
		} else if (c == ';') {
			if (n == 0)
				n = 1;
			n++;
			sub = 0;
		} else if (c >= 0x40 && c <= 0x7e) {
			*final = c;
			*nparams = n;
			return i + 1;
		} else {
			return 0;
		}
	}
	return 0;
}

/* whether a kitty keyboard protocol modifier field (1 + bits) means exactly
 * the given modifiers, ignoring caps and num lock */
static bool client_modifiers_match(unsigned int field, unsigned int mods) {
	if (field == 0)
		field = 1;
	return ((field - 1) & ~(64u|128u)) == mods;
}

/* The start of a sequence is kept until the next read. Those as long as this
 * are not looked at, to treat them the same whether split or not; all keys
 * are shorter. */
#define CLIENT_SPLIT_MAX 64

/* what to remember of the input from one read to the next */
static struct {
	bool in_paste;
	size_t kept; /* bytes of joined which are the start of a sequence */
	char joined[CLIENT_SPLIT_MAX + sizeof(((Packet *)0)->u.msg)];
} client_input;

/* Returns the offset of the detach key in buf or -1. Besides the plain byte
 * the key is recognised in the forms terminals send while an application
 * has enabled the kitty keyboard protocol (CSI code ; mods u) or xterm's
 * modifyOtherKeys (CSI 27 ; mods ; code ~). Pasted text is ignored.
 *
 * *split is set to the offset of a sequence at the end of buf which continues
 * in the next read, len if there is none. */
static ssize_t client_scan_input(const char *buf, size_t len, size_t *split) {
	unsigned char key = (unsigned char)KEY_DETACH;
	unsigned int code = key, mods = 0;
	if (key < 0x20) {
		code = key | 0x40;
		if (code >= 'A' && code <= 'Z')
			code += 'a' - 'A';
		mods = 4; /* ctrl */
	}

	*split = len;
	for (size_t i = 0; i < len; i++) {
		if (buf[i] == '\033' && len - i < CLIENT_SPLIT_MAX)
			*split = i;
		if (buf[i] == '\033' && i + 1 < len && buf[i+1] == '[') {
			unsigned int p[3][2];
			int n;
			char prefix, final;
			size_t seqlen = client_parse_csi(buf + i, len - i, p, &n, &prefix, &final);
			if (seqlen) {
				if (seqlen >= CLIENT_SPLIT_MAX) {
					/* no key, see above */
				} else if (!prefix && final == '~' && n == 1 && p[0][0] == 200) {
					client_input.in_paste = true;
				} else if (!prefix && final == '~' && n == 1 && p[0][0] == 201) {
					client_input.in_paste = false;
				} else if (!client_input.in_paste && !prefix) {
					/* kitty: key code, modifiers with optional event type
					 * (1 press, 2 repeat, 3 release) and optional text */
					if (final == 'u' && n >= 1 && p[0][0] == code &&
					    client_modifiers_match(p[1][0], mods) && p[1][1] != 3)
						return (ssize_t)i;
					/* xterm modifyOtherKeys */
					if (final == '~' && n == 3 && p[0][0] == 27 && p[2][0] == code &&
					    client_modifiers_match(p[1][0], mods))
						return (ssize_t)i;
				}
				i += seqlen - 1;
				*split = len;
				continue;
			}
		}
		if (!client_input.in_paste && (unsigned char)buf[i] == key)
			return (ssize_t)i;
	}
	return -1;
}

/* Same for input as it is read, where a sequence may be split in two: long
 * pastes are read in pieces, and missing the end of one would make the detach
 * key look like pasted text from then on. The start is sent on at once, as
 * it may as well be a lone Escape key, and looked at again with the rest. */
static ssize_t client_find_detach_key(const char *buf, size_t len) {
	char *joined = client_input.joined;
	size_t before = client_input.kept, split;

	memcpy(joined + before, buf, len);
	ssize_t key = client_scan_input(joined, before + len, &split);
	client_input.kept = before + len - split;
	memmove(joined, joined + split, client_input.kept);
	if (key == -1)
		return -1;
	return (size_t)key > before ? key - (ssize_t)before : 0;
}

static int client_mainloop(void) {
	/* Neither signal is missed between looking at what its handler changes and
	 * waiting for it. SIGTERM is only blocked for that, as writing to the
	 * terminal may take forever. */
	sigset_t emptyset, winch, term;
	sigemptyset(&emptyset);
	sigemptyset(&winch);
	sigaddset(&winch, SIGWINCH);
	sigemptyset(&term);
	sigaddset(&term, SIGTERM);
	sigprocmask(SIG_BLOCK, &winch, NULL);

	client.need_resize = true;
	memset(&client_vt, 0, sizeof client_vt);
	modes_init(&client_modes);
	client_send_empty(MSG_ATTACH);

	bool stdin_eof = false;

	while (server.running) {
		/* all input was sent and there is no more: detach, but leave
		 * the session running */
		if (stdin_eof && queue_len(&client.out) == 0)
			return -1;

		sigprocmask(SIG_BLOCK, &term, NULL);
		if (client_terminated) {
			sigprocmask(SIG_UNBLOCK, &term, NULL);
			client_detach();
			return -1;
		}

		fd_set fds, writefds;
		int fdmax = 0;
		FD_ZERO(&fds);
		FD_ZERO(&writefds);
		if (!stdin_eof && queue_len(&client.out) <= CLIENT_INPUT_QUEUE_MAX)
			fds_add(STDIN_FILENO, &fds, &fdmax);
		fds_add(server.socket, &fds, &fdmax);
		if (queue_len(&client.out) > 0)
			fds_add(server.socket, &writefds, &fdmax);

		if (client.need_resize) {
			struct winsize ws;
			if (ioctl(STDIN_FILENO, TIOCGWINSZ, &ws) != -1) {
				Packet pkt = {
					.type = MSG_RESIZE,
					.u = { .ws = { .rows = ws.ws_row, .cols = ws.ws_col } },
					.len = sizeof(pkt.u.ws),
				};
				if (client_send_packet(&pkt))
					client.need_resize = false;
			}
		}

		int r = pselect(fdmax + 1, &fds, &writefds, NULL, NULL, &emptyset);
		int error = errno;
		sigprocmask(SIG_UNBLOCK, &term, NULL);
		if (r == -1) {
			if (is_shortage(error))
				shortage_pause();
			else if (error != EINTR)
				die("client-mainloop");
			continue;
		}

		if (fds_has(server.socket, &writefds))
			client_flush();

		if (fds_has(server.socket, &fds)) {
			Packet *pkt = client_recv_packet();
			if (pkt) {
				switch (pkt->type) {
				case MSG_CONTENT:
				case MSG_REPLAY:
					if (write_all(STDOUT_FILENO, pkt->u.msg, pkt->len) == -1) {
						client_detach();
						return -EPIPE;
					}
					vt_feed(&client_vt, pkt->u.msg, pkt->len, &(VtSink){
						.text = modes_text, .seq = modes_seq, .data = &client_modes });
					break;
				case MSG_RESIZE:
					client.need_resize = true;
					break;
				case MSG_EXIT:
					client_send_packet(pkt);
					client_drain_queue(now_ms() + CLIENT_DETACH_TIMEOUT_MS);
					close(server.socket);
					return (int)pkt->u.i;
				}
			}
		}

		if (fds_has(STDIN_FILENO, &fds)) {
			Packet pkt = { .type = MSG_CONTENT };
			ssize_t len = read(STDIN_FILENO, pkt.u.msg, sizeof(pkt.u.msg));
			if (len == -1 && errno != EAGAIN && errno != EINTR)
				die("client-stdin");
			if (len > 0) {
				debug("client-stdin: %c\n", pkt.u.msg[0]);
				pkt.len = (uint32_t)len;
				ssize_t detach;
				if ((detach = client_find_detach_key(pkt.u.msg, pkt.len)) != -1) {
					if (detach > 0) {
						pkt.len = (uint32_t)detach;
						client_send_packet(&pkt);
					}
					client_detach();
					return -1;
				} else {
					client_send_packet(&pkt);
				}
			} else if (len == 0) {
				debug("client-stdin: EOF\n");
				stdin_eof = true;
			}
		}
	}

	return -EIO;
}
