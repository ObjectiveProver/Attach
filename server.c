/* Essential for full screen programs: the replay restores what they wrote,
 * which may be older than the last redraw or cut off, and they only redraw
 * when the size changes. So the pty is made one row smaller for this long. */
#define REDRAW_RESIZE_DELAY_MS 100

/* A client may accept output more slowly than the application writes it.
 * The rest is queued, and past CLIENT_QUEUE_MAX the pty is no longer read, so
 * that the application waits as it does for any slow terminal. A client whose
 * terminal is gone (the laptop went to sleep, the network dropped) accepts
 * nothing at all, for as long as its connection takes to time out: it is
 * disconnected after CLIENT_STALL_TIMEOUT_MS, as the session has to go on
 * without it. */
#define CLIENT_QUEUE_MAX (64 * 1024)
#define CLIENT_STALL_TIMEOUT_MS 10000

/* An application may not read its input for a while either, or never: what
 * clients send is queued, and past INPUT_QUEUE_MAX clients are not read. A
 * paste is then held back in the client, whose detach key works as long as
 * it has read all that was typed before. */
#define INPUT_QUEUE_MAX (1024 * 1024)

/* The session ends with its command, but a process that one left in the
 * background may keep the pty open. What the command wrote last may still be
 * on its way through the pty: it is read for at least EXIT_DRAIN_MS, then
 * until there is nothing to read or, as the background process may write
 * without end, more was read than the kernel buffers. */
#define EXIT_DRAIN_MS 100
#define EXIT_OUTPUT_MAX (128 * 1024)

static Client *client_malloc(int socket) {
	Client *c = calloc(1, sizeof(Client));
	if (!c)
		return NULL;
	c->socket = socket;
	return c;
}

static void client_free(Client *c) {
	if (!c)
		return;
	if (c->socket > 0)
		close(c->socket);
	queue_clear(&c->out);
	free(c);
}

/* the client which attached last controls the window size */
static Client *server_primary_client(void) {
	Client *c = server.clients;
	while (c && !c->replayed)
		c = c->next;
	return c;
}

/* The list of sessions learns their state from the permissions of the socket,
 * without having to ask each server: S_IXUSR is set while a client is
 * attached, S_IXGRP once the application has ended. The kernel uses neither
 * for sockets. The time of this change (st_ctime) tells when the session was
 * last used, so a client which only asks for the pid must not cause one. */
static void server_mark_socket(void) {
	mode_t mode = S_IRUSR|S_IWUSR;
	if (server_primary_client())
		mode |= S_IXUSR;
	if (server.exit_status != -1)
		mode |= S_IXGRP;
	chmod(sockaddr.sun_path, mode);
}

static int server_create_socket(const char *name) {
	if (!set_socket_name(&sockaddr, name))
		return -1;
	int fd = socket(AF_UNIX, SOCK_STREAM, 0);
	if (fd == -1)
		return -1;
	mode_t mask = umask(S_IXUSR|S_IRWXG|S_IRWXO);
	int r = bind(fd, (struct sockaddr*)&sockaddr, sockaddr_len(&sockaddr));
	umask(mask);

	if (r == -1) {
		close(fd);
		return -1;
	}

	if (listen(fd, 5) == -1) {
		unlink(sockaddr.sun_path);
		close(fd);
		return -1;
	}

	return fd;
}

static int set_non_blocking(int fd) {
	int flags;
	if ((flags = fcntl(fd, F_GETFL, 0)) == -1)
		flags = 0;
	return fcntl(fd, F_SETFL, flags | O_NONBLOCK);
}

static bool server_read_pty(Packet *pkt) {
	pkt->type = MSG_CONTENT;
	ssize_t len = read(server.pty, pkt->u.msg, sizeof(pkt->u.msg));
	if (len > 0)
		pkt->len = (uint32_t)len;
	else if (len == 0)
		server.running = false;
	else if (len == -1 && errno != EAGAIN && errno != EINTR && errno != EWOULDBLOCK)
		server.running = false;
	print_packet("server-read-pty:", pkt);
	return len > 0;
}

static void server_flush_input(void) {
	if (queue_flush(&server.input, server.pty))
		return;
	debug("server-write-pty: FAILED\n");
	server.running = false;
}

/* Passes on the last c->held bytes of the client's packet. Without memory to
 * queue what the application does not take, that stays where it is, and the
 * client is not read until it is gone: no input is lost. */
static void server_write_pty(Client *c) {
	Packet *pkt = &c->in.pkt;
	print_packet("server-write-pty:", pkt);
	ssize_t n = queue_write(&server.input, server.pty, pkt->u.msg + pkt->len - c->held, c->held);
	if (n == -1) {
		debug("server-write-pty: FAILED\n");
		server.running = false;
	} else {
		c->held -= (size_t)n;
	}
}

/* the next packet, valid until the next call, NULL if there is none */
static Packet *server_recv_packet(Client *c) {
	switch (recv_packet(c->socket, &c->in)) {
	case PACKET_READY:
		print_packet("server-recv:", &c->in.pkt);
		return &c->in.pkt;
	case PACKET_PARTIAL:
		return NULL;
	case PACKET_ERROR:
		break;
	}
	debug("server-recv: FAILED\n");
	c->disconnected = true;
	return NULL;
}

static void server_flush_client(Client *c) {
	size_t len = queue_len(&c->out);
	if (!queue_flush(&c->out, c->socket)) {
		debug("server-send: FAILED\n");
		c->disconnected = true;
	} else if (queue_len(&c->out) < len) {
		c->progress = now_ms();
	}
}

/* A client without a part of the output would show a wrong screen: without
 * memory to queue it, it is disconnected and can attach again. */
static void server_send_packet(Client *c, Packet *pkt) {
	print_packet("server-send:", pkt);
	size_t before = queue_len(&c->out), len = packet_size(pkt);
	if (queue_write(&c->out, c->socket, (char *)pkt, len) != (ssize_t)len) {
		debug("server-send: FAILED\n");
		c->disconnected = true;
	} else if (before == 0 || queue_len(&c->out) < before + len) {
		c->progress = now_ms();
	}
}

static void server_send_data(Client *c, uint32_t type, const char *buf, size_t len) {
	Packet pkt = { .type = type };
	while (len > 0 && !c->disconnected) {
		size_t n = len < sizeof(pkt.u.msg) ? len : sizeof(pkt.u.msg);
		memcpy(pkt.u.msg, buf, n);
		pkt.len = (uint32_t)n;
		server_send_packet(c, &pkt);
		buf += n;
		len -= n;
	}
}

/* Sends the recorded output, preceded by the terminal modes in effect at its
 * start. Live output follows from the next pty read on. */
static void server_send_replay(Client *c) {
	Replay *r = &server.replay;
	char buf[4096];
	size_t len;

	c->replayed = true;
	c->skip_output = true;
	server_mark_socket();
	if (r->max == 0)
		return;

	len = (size_t)snprintf(buf, sizeof buf, "\033[H\033[2J");
	len += modes_restore_sequence(&r->modes, buf + len, sizeof(buf) - len);
	/* the record starts inside of a string which is longer than it */
	len += vt_pending(&r->out, false, buf + len, sizeof(buf) - len);
	server_send_data(c, MSG_REPLAY, buf, len);
	if (r->buf)
		server_send_data(c, MSG_REPLAY, r->buf + r->start, r->end - r->start);
	len = vt_pending(&r->in, true, buf, sizeof buf);
	server_send_data(c, MSG_REPLAY, buf, len);
}

static void server_resize(Client *c, Packet *pkt) {
	struct winsize ws = { 0 }, cur;
	ws.ws_row = pkt->u.ws.rows;
	ws.ws_col = pkt->u.ws.cols;
	server.resize_pending = false;
	debug("server-ioct: TIOCSWINSZ\n");
	if (c->need_redraw && ws.ws_row > 1 && ioctl(server.pty, TIOCGWINSZ, &cur) != -1 &&
	    cur.ws_row == ws.ws_row && cur.ws_col == ws.ws_col) {
		/* applications ignore a SIGWINCH which does not come with a
		 * size change, shrink the pty and restore its size shortly after */
		struct winsize shrunk = ws;
		shrunk.ws_row--;
		ioctl(server.pty, TIOCSWINSZ, &shrunk);
		server.resize_ws = ws;
		server.resize_pending = true;
		server.resize_due = now_ms() + REDRAW_RESIZE_DELAY_MS;
	} else {
		ioctl(server.pty, TIOCSWINSZ, &ws);
	}
}

/* restores the pty size after a forced redraw once it is due */
static void server_finish_resize(void) {
	if (!server.resize_pending || now_ms() < server.resize_due)
		return;
	server.resize_pending = false;
	ioctl(server.pty, TIOCSWINSZ, &server.resize_ws);
	kill(-server.pid, SIGWINCH);
}

static void server_pty_died_handler(int sig) {
	int errsv = errno;
	int status;

	while (waitpid(-1, &status, WNOHANG) > 0) {
		/* killed by a signal: the status a shell gives it */
		server.exit_status = WIFSIGNALED(status) ? 128 + WTERMSIG(status) : WEXITSTATUS(status);
		server_mark_socket();
	}

	debug("server pty died: %d\n", server.exit_status);
	errno = errsv;
}

static void server_sigterm_handler(int sig) {
	exit(EXIT_FAILURE); /* invoke atexit handler */
}

static Client *server_accept_client(void) {
	int newfd = accept(server.socket, NULL, NULL);
	if (newfd == -1 && is_shortage(errno))
		shortage_pause(); /* the client goes on waiting */
	/* select can't wait for more */
	if (newfd == -1 || newfd >= FD_SETSIZE || set_non_blocking(newfd) == -1)
		goto error;
	Client *c = client_malloc(newfd);
	if (!c)
		goto error;
	c->socket = newfd;
	c->next = server.clients;
	server.clients = c;
	server.read_pty = true;

	Packet pkt = {
		.type = MSG_PID,
		.len = sizeof pkt.u.l,
		.u.l = (uint64_t)getpid(),
	};
	server_send_packet(c, &pkt);

	return c;
error:
	if (newfd != -1)
		close(newfd);
	return NULL;
}

/* Creates the socket again if it was deleted. As all handlers of the server
 * this only runs while it waits, see server_mainloop, so it may do more than
 * a signal handler usually can. */
static void server_sigusr1_handler(int sig) {
	session_dir[0] = '\0'; /* may have been deleted as well */
	int socket = server_create_socket(server.session_name);
	if (socket != -1) {
		if (server.socket)
			close(server.socket);
		server.socket = socket;
		server_mark_socket();
	}
}

static void server_atexit_handler(void) {
	unlink(sockaddr.sun_path);
}

/* tells the clients which got all the output how the application ended */
static void server_send_exit_status(void) {
	if (server.running || server.exit_status == -1)
		return;
	for (Client *c = server.clients; c; c = c->next) {
		if (!c->replayed || c->exit_sent)
			continue;
		Packet pkt = {
			.type = MSG_EXIT,
			.u.i = (uint32_t)server.exit_status,
			.len = sizeof(pkt.u.i),
		};
		server_send_packet(c, &pkt);
		c->exit_sent = true;
	}
}

/* earliest of the time to wait and the time left until due */
static int64_t wait_until(int64_t wait, int64_t due) {
	int64_t left = due - now_ms();
	if (left < 0)
		left = 0;
	return wait == -1 || left < wait ? left : wait;
}

static void server_mainloop(void) {
	bool exit_packet_delivered = false;

	/* signals are only handled while waiting in pselect: none is missed
	 * between looking at what a handler changes and waiting for it, and
	 * handlers never interrupt anything else */
	sigset_t blocked, unblocked;
	sigemptyset(&blocked);
	sigaddset(&blocked, SIGCHLD);
	sigaddset(&blocked, SIGTERM);
	sigaddset(&blocked, SIGINT);
	sigaddset(&blocked, SIGUSR1);
	sigprocmask(SIG_BLOCK, &blocked, &unblocked);

	while (server.clients || !exit_packet_delivered) {
		fd_set readfds, writefds;
		int fdmax = 0;
		int64_t wait = -1; /* milliseconds, -1 without limit */
		bool congested = false;

		server_finish_resize();
		server_send_exit_status();
		if (server.exit_status != -1 && !server.exit_due)
			server.exit_due = now_ms() + EXIT_DRAIN_MS;
		if (!server.running)
			queue_clear(&server.input); /* nobody left to read it */

		FD_ZERO(&readfds);
		FD_ZERO(&writefds);
		fds_add(server.socket, &readfds, &fdmax);
		for (Client *c = server.clients; c; c = c->next) {
			if (!server.running)
				c->held = 0;
			if (c->held > 0)
				fds_add(server.pty, &writefds, &fdmax);
			else if (queue_len(&server.input) <= INPUT_QUEUE_MAX)
				fds_add(c->socket, &readfds, &fdmax);
			if (queue_len(&c->out) > 0)
				fds_add(c->socket, &writefds, &fdmax);
			if (queue_len(&c->out) > CLIENT_QUEUE_MAX) {
				int64_t due = c->progress + CLIENT_STALL_TIMEOUT_MS;
				congested = true;
				if (now_ms() >= due)
					c->disconnected = true;
				wait = wait_until(wait, due);
			}
			if (c->disconnected)
				wait = 0; /* removed below */
		}
		/* Output is not read before the first client connects. With the
		 * replay it would get that output anyway, without (see
		 * REPLAY_BUFFER_SIZE) it would be lost. */
		if (server.running && server.read_pty && !congested)
			fds_add(server.pty, &readfds, &fdmax);
		if (queue_len(&server.input) > 0)
			fds_add(server.pty, &writefds, &fdmax);
		bool ending = server.running && server.read_pty && !congested && server.exit_due;
		if (ending)
			wait = wait_until(wait, server.exit_due);
		if (server.resize_pending)
			wait = wait_until(wait, server.resize_due);

		struct timespec ts = { .tv_sec = wait / 1000, .tv_nsec = wait % 1000 * 1000000L };
		if (pselect(fdmax+1, &readfds, &writefds, NULL, wait == -1 ? NULL : &ts, &unblocked) == -1) {
			if (errno == EINTR)
				continue;
			if (is_shortage(errno)) {
				shortage_pause();
				continue;
			}
			die("server-mainloop");
		}

		bool pty_data = false;
		Packet pty_packet;

		if (fds_has(server.socket, &readfds))
			server_accept_client();

		if (fds_has(server.pty, &writefds))
			server_flush_input();
		if (fds_has(server.pty, &readfds))
			pty_data = server_read_pty(&pty_packet);
		if (pty_data)
			replay_write(&server.replay, pty_packet.u.msg, pty_packet.len);
		if (ending) {
			if (pty_data)
				server.exit_output += pty_packet.len;
			if (now_ms() >= server.exit_due && (!pty_data || server.exit_output > EXIT_OUTPUT_MAX))
				server.running = false;
		}

		for (Client **prev_next = &server.clients, *c = server.clients; c;) {
			Packet *pkt = NULL;
			if (c->held > 0 && fds_has(server.pty, &writefds))
				server_write_pty(c);
			if (!c->disconnected && fds_has(c->socket, &writefds))
				server_flush_client(c);
			if (!c->disconnected && fds_has(c->socket, &readfds))
				pkt = server_recv_packet(c);
			if (pkt) {
				switch (pkt->type) {
				case MSG_CONTENT:
					c->held = pkt->len;
					server_write_pty(c);
					break;
				case MSG_ATTACH:
					c->need_redraw = true;
					server_send_replay(c);
					break;
				case MSG_RESIZE:
					if (c == server_primary_client())
						server_resize(c, pkt);
					c->need_redraw = false;
					kill(-server.pid, SIGWINCH);
					break;
				case MSG_EXIT:
					exit_packet_delivered = true;
					/* fall through */
				case MSG_DETACH:
					c->disconnected = true;
					break;
				default: /* ignore package */
					break;
				}
			}

			if (c->disconnected) {
				bool attached = c->replayed;
				bool primary = (c == server_primary_client());
				Client *t = c->next;
				client_free(c);
				*prev_next = c = t;
				if (primary && server_primary_client()) {
					Packet resize = {
						.type = MSG_RESIZE,
						.len = 0,
					};
					server_send_packet(server_primary_client(), &resize);
				}
				if (attached)
					server_mark_socket();
				continue;
			}

			if (pty_data && c->replayed && !c->skip_output)
				server_send_packet(c, &pty_packet);
			c->skip_output = false;
			prev_next = &c->next;
			c = c->next;
		}
	}

	exit(EXIT_SUCCESS);
}
