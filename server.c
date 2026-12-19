/* how long the pty stays one row smaller to make the application redraw */
#define REDRAW_RESIZE_DELAY_MS 100

#define FD_SET_MAX(fd, set, maxfd) do { \
		FD_SET(fd, set);        \
		if (fd > maxfd)         \
			maxfd = fd;     \
	} while (0)

static Client *client_malloc(int socket) {
	Client *c = calloc(1, sizeof(Client));
	if (!c)
		return NULL;
	c->socket = socket;
	return c;
}

static void client_free(Client *c) {
	if (c && c->socket > 0)
		close(c->socket);
	free(c);
}

static void server_mark_socket_exec(bool exec, bool usr) {
	struct stat sb;
	if (stat(sockaddr.sun_path, &sb) == -1)
		return;
	mode_t mode = sb.st_mode;
	mode_t flag = usr ? S_IXUSR : S_IXGRP;
	if (exec)
		mode |= flag;
	else
		mode &= ~flag;
	chmod(sockaddr.sun_path, mode);
}

static int server_create_socket(const char *name) {
	if (!set_socket_name(&sockaddr, name))
		return -1;
	int fd = socket(AF_UNIX, SOCK_STREAM, 0);
	if (fd == -1)
		return -1;
	socklen_t socklen = offsetof(struct sockaddr_un, sun_path) + strlen(sockaddr.sun_path) + 1;
	mode_t mask = umask(S_IXUSR|S_IRWXG|S_IRWXO);
	int r = bind(fd, (struct sockaddr*)&sockaddr, socklen);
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

static int server_set_socket_non_blocking(int sock) {
	int flags;
	if ((flags = fcntl(sock, F_GETFL, 0)) == -1)
		flags = 0;
    	return fcntl(sock, F_SETFL, flags | O_NONBLOCK);
}

static bool server_read_pty(Packet *pkt) {
	pkt->type = MSG_CONTENT;
	ssize_t len = read(server.pty, pkt->u.msg, sizeof(pkt->u.msg));
	if (len > 0)
		pkt->len = len;
	else if (len == 0)
		server.running = false;
	else if (len == -1 && errno != EAGAIN && errno != EINTR && errno != EWOULDBLOCK)
		server.running = false;
	print_packet("server-read-pty:", pkt);
	return len > 0;
}

static bool server_write_pty(Packet *pkt) {
	print_packet("server-write-pty:", pkt);
	size_t size = pkt->len;
	if (write_all(server.pty, pkt->u.msg, size) == size)
		return true;
	debug("FAILED\n");
	server.running = false;
	return false;
}

static bool server_recv_packet(Client *c, Packet *pkt) {
	if (recv_packet(c->socket, pkt)) {
		print_packet("server-recv:", pkt);
		return true;
	}
	debug("server-recv: FAILED\n");
	c->state = STATE_DISCONNECTED;
	return false;
}

static bool server_send_packet(Client *c, Packet *pkt) {
	print_packet("server-send:", pkt);
	if (send_packet(c->socket, pkt))
		return true;
	debug("FAILED\n");
	c->state = STATE_DISCONNECTED;
	return false;
}

static void server_send_data(Client *c, uint32_t type, const char *buf, size_t len) {
	Packet pkt = { .type = type };
	while (len > 0 && c->state != STATE_DISCONNECTED) {
		size_t n = len < sizeof(pkt.u.msg) ? len : sizeof(pkt.u.msg);
		memcpy(pkt.u.msg, buf, n);
		pkt.len = n;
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
	if (r->max == 0)
		return;

	len = snprintf(buf, sizeof buf, "\033[H\033[2J");
	len += modes_restore_sequence(&r->modes, buf + len, sizeof(buf) - len);
	server_send_data(c, MSG_REPLAY, buf, len);
	if (r->buf)
		server_send_data(c, MSG_REPLAY, r->buf + r->start, r->end - r->start);
	len = vt_pending(&r->in, buf, sizeof buf);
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
		clock_gettime(CLOCK_MONOTONIC, &server.resize_due);
		server.resize_due.tv_nsec += REDRAW_RESIZE_DELAY_MS * 1000000L;
		if (server.resize_due.tv_nsec >= 1000000000L) {
			server.resize_due.tv_sec++;
			server.resize_due.tv_nsec -= 1000000000L;
		}
	} else {
		ioctl(server.pty, TIOCSWINSZ, &ws);
	}
}

/* Restores the pty size after a forced redraw once it is due. Returns the
 * select timeout until then, NULL if nothing is pending. */
static struct timeval *server_pending_resize(struct timeval *tv) {
	if (!server.resize_pending)
		return NULL;
	struct timespec now;
	clock_gettime(CLOCK_MONOTONIC, &now);
	long ms = (server.resize_due.tv_sec - now.tv_sec) * 1000 +
	          (server.resize_due.tv_nsec - now.tv_nsec) / 1000000;
	if (ms <= 0) {
		server.resize_pending = false;
		ioctl(server.pty, TIOCSWINSZ, &server.resize_ws);
		kill(-server.pid, SIGWINCH);
		return NULL;
	}
	tv->tv_sec = ms / 1000;
	tv->tv_usec = (ms % 1000) * 1000;
	return tv;
}

static void server_pty_died_handler(int sig) {
	int errsv = errno;
	pid_t pid;

	while ((pid = waitpid(-1, &server.exit_status, WNOHANG)) != 0) {
		if (pid == -1)
			break;
		server.exit_status = WEXITSTATUS(server.exit_status);
		server_mark_socket_exec(true, false);
	}

	debug("server pty died: %d\n", server.exit_status);
	errno = errsv;
}

static void server_sigterm_handler(int sig) {
	exit(EXIT_FAILURE); /* invoke atexit handler */
}

static Client *server_accept_client(void) {
	int newfd = accept(server.socket, NULL, NULL);
	if (newfd == -1 || server_set_socket_non_blocking(newfd) == -1)
		goto error;
	Client *c = client_malloc(newfd);
	if (!c)
		goto error;
	if (!server.clients)
		server_mark_socket_exec(true, true);
	c->socket = newfd;
	c->state = STATE_CONNECTED;
	c->next = server.clients;
	server.clients = c;
	server.read_pty = true;

	Packet pkt = {
		.type = MSG_PID,
		.len = sizeof pkt.u.l,
		.u.l = getpid(),
	};
	server_send_packet(c, &pkt);

	return c;
error:
	if (newfd != -1)
		close(newfd);
	return NULL;
}

static void server_sigusr1_handler(int sig) {
	int socket = server_create_socket(server.session_name);
	if (socket != -1) {
		if (server.socket)
			close(server.socket);
		server.socket = socket;
	}
}

static void server_atexit_handler(void) {
	unlink(sockaddr.sun_path);
}

static void server_mainloop(void) {
	atexit(server_atexit_handler);
	fd_set new_readfds, new_writefds;
	FD_ZERO(&new_readfds);
	FD_ZERO(&new_writefds);
	FD_SET(server.socket, &new_readfds);
	int new_fdmax = server.socket;
	bool exit_packet_delivered = false;

	if (server.read_pty)
		FD_SET_MAX(server.pty, &new_readfds, new_fdmax);

	while (server.clients || !exit_packet_delivered) {
		int fdmax = new_fdmax;
		fd_set readfds = new_readfds;
		fd_set writefds = new_writefds;
		FD_SET_MAX(server.socket, &readfds, fdmax);
		struct timeval tv, *timeout = server_pending_resize(&tv);

		if (select(fdmax+1, &readfds, &writefds, NULL, timeout) == -1) {
			if (errno == EINTR)
				continue;
			die("server-mainloop");
		}

		FD_ZERO(&new_readfds);
		FD_ZERO(&new_writefds);
		new_fdmax = server.socket;

		bool pty_data = false;

		Packet server_packet, client_packet;

		if (FD_ISSET(server.socket, &readfds))
			server_accept_client();

		if (FD_ISSET(server.pty, &readfds))
			pty_data = server_read_pty(&server_packet);
		if (pty_data)
			replay_write(&server.replay, server_packet.u.msg, server_packet.len);

		for (Client **prev_next = &server.clients, *c = server.clients; c;) {
			if (FD_ISSET(c->socket, &readfds) && server_recv_packet(c, &client_packet)) {
				switch (client_packet.type) {
				case MSG_CONTENT:
					server_write_pty(&client_packet);
					break;
				case MSG_ATTACH:
					c->need_redraw = true;
					server_send_replay(c);
					break;
				case MSG_RESIZE:
					c->state = STATE_ATTACHED;
					if (c == server.clients)
						server_resize(c, &client_packet);
					c->need_redraw = false;
					kill(-server.pid, SIGWINCH);
					break;
				case MSG_EXIT:
					exit_packet_delivered = true;
					/* fall through */
				case MSG_DETACH:
					c->state = STATE_DISCONNECTED;
					break;
				default: /* ignore package */
					break;
				}
			}

			if (c->state == STATE_DISCONNECTED) {
				bool first = (c == server.clients);
				Client *t = c->next;
				client_free(c);
				*prev_next = c = t;
				if (first && server.clients) {
					Packet pkt = {
						.type = MSG_RESIZE,
						.len = 0,
					};
					server_send_packet(server.clients, &pkt);
				} else if (!server.clients) {
					server_mark_socket_exec(false, true);
				}
				continue;
			}

			FD_SET_MAX(c->socket, &new_readfds, new_fdmax);

			if (pty_data && c->replayed && !c->skip_output)
				server_send_packet(c, &server_packet);
			c->skip_output = false;
			/* the exit status follows the replay of the final output */
			if (!server.running && c->replayed) {
				if (server.exit_status != -1) {
					Packet pkt = {
						.type = MSG_EXIT,
						.u.i = server.exit_status,
						.len = sizeof(pkt.u.i),
					};
					if (!server_send_packet(c, &pkt))
						FD_SET_MAX(c->socket, &new_writefds, new_fdmax);
				} else {
					FD_SET_MAX(c->socket, &new_writefds, new_fdmax);
				}
			}
			prev_next = &c->next;
			c = c->next;
		}

		if (server.running && server.read_pty)
			FD_SET_MAX(server.pty, &new_readfds, new_fdmax);
	}

	exit(EXIT_SUCCESS);
}
