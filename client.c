static void client_sigwinch_handler(int sig) {
	client.need_resize = true;
}

static bool client_send_packet(Packet *pkt) {
	print_packet("client-send:", pkt);
	if (send_packet(server.socket, pkt))
		return true;
	debug("FAILED\n");
	server.running = false;
	return false;
}

static bool client_recv_packet(Packet *pkt) {
	if (recv_packet(server.socket, pkt)) {
		print_packet("client-recv:", pkt);
		return true;
	}
	debug("client-recv: FAILED\n");
	server.running = false;
	return false;
}

/* Undo what the application may have changed in the terminal, so the shell
 * the client returns to is not left with e.g. the kitty keyboard protocol or
 * mouse reporting enabled. Kitty keyboard flags are kept per screen, so they
 * are reset on both sides of leaving the alternate screen. */
#define TERMINAL_RESET \
	"\033[r"                         /* scroll region */ \
	"\033[<99u\033[=0;1u"            /* kitty keyboard protocol */ \
	"\033[?1049l"                    /* alternate screen */ \
	"\033[<99u\033[=0;1u" \
	"\033[>4;0m"                     /* xterm modifyOtherKeys */ \
	"\033[?1l\033>"                  /* cursor and keypad keys */ \
	"\033[?9l\033[?1000l\033[?1002l\033[?1003l" /* mouse reporting */ \
	"\033[?1005l\033[?1006l\033[?1015l\033[?1016l" \
	"\033[?1004l"                    /* focus events */ \
	"\033[?2004l"                    /* bracketed paste */ \
	"\033[?2026l"                    /* synchronized output */ \
	"\033[?2031l\033[?2048l"         /* colour scheme and resize reports */ \
	"\033[?7h\033[?25h\033[0 q\033[0m" /* wrapping, cursor, attributes */

static bool terminal_setup;

static void client_restore_terminal(void) {
	if (!has_term || !terminal_setup)
		return;
	terminal_setup = false;
	tcsetattr(STDIN_FILENO, TCSAFLUSH, &orig_term);
	/* continue below whatever the application left on screen */
	printf("%s\033[999;1H\r\n", TERMINAL_RESET);
	fflush(stdout);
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

	cur_term = orig_term;
	cur_term.c_iflag &= ~(IGNBRK|BRKINT|PARMRK|ISTRIP|INLCR|IGNCR|ICRNL|IXON|IXOFF);
	cur_term.c_oflag &= ~(OPOST);
	cur_term.c_lflag &= ~(ECHO|ECHONL|ICANON|ISIG|IEXTEN);
	cur_term.c_cflag &= ~(CSIZE|PARENB);
	cur_term.c_cflag |= CS8;
	cur_term.c_cc[VLNEXT] = _POSIX_VDISABLE;
	cur_term.c_cc[VMIN] = 1;
	cur_term.c_cc[VTIME] = 0;
	tcsetattr(STDIN_FILENO, TCSANOW, &cur_term);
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
		unsigned char c = buf[i];
		if (c >= '0' && c <= '9') {
			if (n == 0)
				n = 1;
			if (n <= 3 && sub < 2)
				params[n-1][sub] = params[n-1][sub] * 10 + (c - '0');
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

static bool client_in_paste;

/* Returns the offset of the detach key in buf or -1. Besides the plain byte
 * the key is recognised in the forms terminals send while an application
 * has enabled the kitty keyboard protocol (CSI code ; mods u) or xterm's
 * modifyOtherKeys (CSI 27 ; mods ; code ~). Pasted text is ignored. */
static ssize_t client_find_detach_key(const char *buf, size_t len) {
	unsigned char key = KEY_DETACH;
	unsigned int code = key, mods = 0;
	if (key < 0x20) {
		code = key | 0x40;
		if (code >= 'A' && code <= 'Z')
			code += 'a' - 'A';
		mods = 4; /* ctrl */
	}

	for (size_t i = 0; i < len; i++) {
		if (buf[i] == '\033' && i + 1 < len && buf[i+1] == '[') {
			unsigned int p[3][2];
			int n;
			char prefix, final;
			size_t seqlen = client_parse_csi(buf + i, len - i, p, &n, &prefix, &final);
			if (seqlen) {
				if (!prefix && final == '~' && n == 1 && p[0][0] == 200) {
					client_in_paste = true;
				} else if (!prefix && final == '~' && n == 1 && p[0][0] == 201) {
					client_in_paste = false;
				} else if (!client_in_paste && !prefix) {
					/* kitty: key code, modifiers with optional event type
					 * (1 press, 2 repeat, 3 release) and optional text */
					if (final == 'u' && n >= 1 && p[0][0] == code &&
					    client_modifiers_match(p[1][0], mods) && p[1][1] != 3)
						return i;
					/* xterm modifyOtherKeys */
					if (final == '~' && n == 3 && p[0][0] == 27 && p[2][0] == code &&
					    client_modifiers_match(p[1][0], mods))
						return i;
				}
				i += seqlen - 1;
				continue;
			}
		}
		if (!client_in_paste && (unsigned char)buf[i] == key)
			return i;
	}
	return -1;
}

static int client_mainloop(void) {
	sigset_t emptyset, blockset;
	sigemptyset(&emptyset);
	sigemptyset(&blockset);
	sigaddset(&blockset, SIGWINCH);
	sigprocmask(SIG_BLOCK, &blockset, NULL);

	client.need_resize = true;
	/* the flags field is no longer used, it is sent empty so that servers
	 * started by older versions read no stale flags */
	Packet pkt = {
		.type = MSG_ATTACH,
		.u.i = 0,
		.len = sizeof(pkt.u.i),
	};
	client_send_packet(&pkt);

	while (server.running) {
		fd_set fds;
		FD_ZERO(&fds);
		FD_SET(STDIN_FILENO, &fds);
		FD_SET(server.socket, &fds);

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

		if (pselect(server.socket+1, &fds, NULL, NULL, NULL, &emptyset) == -1) {
			if (errno == EINTR)
				continue;
			die("client-mainloop");
		}

		if (FD_ISSET(server.socket, &fds)) {
			Packet pkt;
			if (client_recv_packet(&pkt)) {
				switch (pkt.type) {
				case MSG_CONTENT:
				case MSG_REPLAY:
					write_all(STDOUT_FILENO, pkt.u.msg, pkt.len);
					break;
				case MSG_RESIZE:
					client.need_resize = true;
					break;
				case MSG_EXIT:
					client_send_packet(&pkt);
					close(server.socket);
					return pkt.u.i;
				}
			}
		}

		if (FD_ISSET(STDIN_FILENO, &fds)) {
			Packet pkt = { .type = MSG_CONTENT };
			ssize_t len = read(STDIN_FILENO, pkt.u.msg, sizeof(pkt.u.msg));
			if (len == -1 && errno != EAGAIN && errno != EINTR)
				die("client-stdin");
			if (len > 0) {
				debug("client-stdin: %c\n", pkt.u.msg[0]);
				pkt.len = len;
				ssize_t detach;
				if (KEY_REDRAW && pkt.u.msg[0] == KEY_REDRAW) {
					client.need_resize = true;
				} else if ((detach = client_find_detach_key(pkt.u.msg, len)) != -1) {
					if (detach > 0) {
						pkt.len = detach;
						client_send_packet(&pkt);
					}
					pkt.type = MSG_DETACH;
					pkt.len = 0;
					client_send_packet(&pkt);
					close(server.socket);
					return -1;
				} else {
					client_send_packet(&pkt);
				}
			} else if (len == 0) {
				debug("client-stdin: EOF\n");
				return -1;
			}
		}
	}

	return -EIO;
}
