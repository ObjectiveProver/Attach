/*
 * Copyright (c) 2013-2018 Marc André Tanner <mat at brain-dump.org>
 * Copyright (c) 2026 Jaime Hernandez
 *
 * Permission to use, copy, modify, and/or distribute this software for any
 * purpose with or without fee is hereby granted, provided that the above
 * copyright notice and this permission notice appear in all copies.
 *
 * THE SOFTWARE IS PROVIDED "AS IS" AND THE AUTHOR DISCLAIMS ALL WARRANTIES
 * WITH REGARD TO THIS SOFTWARE INCLUDING ALL IMPLIED WARRANTIES OF
 * MERCHANTABILITY AND FITNESS. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR
 * ANY SPECIAL, DIRECT, INDIRECT, OR CONSEQUENTIAL DAMAGES OR ANY DAMAGES
 * WHATSOEVER RESULTING FROM LOSS OF USE, DATA OR PROFITS, WHETHER IN AN
 * ACTION OF CONTRACT, NEGLIGENCE OR OTHER TORTIOUS ACTION, ARISING OUT OF
 * OR IN CONNECTION WITH THE USE OR PERFORMANCE OF THIS SOFTWARE.
 */
#include <errno.h>
#include <fcntl.h>
#include <inttypes.h>
#include <stdio.h>
#include <stdarg.h>
#include <stdlib.h>
#include <stdbool.h>
#include <stddef.h>
#include <signal.h>
#include <stdint.h>
#include <libgen.h>
#include <string.h>
#include <limits.h>
#include <dirent.h>
#include <termios.h>
#include <time.h>
#include <unistd.h>
#include <pwd.h>
#include <poll.h>
#include <sys/select.h>
#include <sys/stat.h>
#include <sys/ioctl.h>
#include <sys/types.h>
#include <sys/wait.h>
#include <sys/socket.h>
#include <sys/un.h>
#include <pty.h>

#ifndef CTRL
  #define CTRL(k)   ((k) & 0x1F)
#endif

/* command to run if none is given and neither $ATTACH_CMD nor $SHELL is set */
#define ATTACH_DEFAULT_SHELL "/bin/sh"
/* key to detach from a session */
static const char KEY_DETACH = CTRL('\\');
/* bytes of recent output kept by the server and replayed to a client when it
 * attaches, to restore its screen and scrollback (0 disables the replay) */
#define REPLAY_BUFFER_SIZE (1024 * 1024)
/* Where to place the "attach" directory storing all session socket files.
 * The first directory to succeed is used: if one stops being usable, the
 * sessions in it are neither listed nor found until it is again. The "attach"
 * is the name the program was started as, one renamed has its own sessions. */
static struct Dir {
	const char *path; /* fixed (absolute) path to a directory */
	const char *env;  /* environment variable to use if (set) */
	bool personal;    /* if false a user owned sub directory will be created */
} socket_dirs[] = {
	{ .env  = "ATTACH_SOCKET_DIR", false },
	{ .env  = "HOME",              true  },
	{ .env  = "TMPDIR",            false },
	{ .path = "/tmp",              false },
};

#define countof(arr) (sizeof(arr) / sizeof((arr)[0]))

#include "replay.c"

enum PacketType {
	MSG_CONTENT = 0,
	MSG_ATTACH  = 1,
	MSG_DETACH  = 2,
	MSG_RESIZE  = 3,
	MSG_EXIT    = 4,
	MSG_PID     = 5,
	MSG_REPLAY  = 6,
};

typedef struct {
	uint32_t type;
	uint32_t len;
	union {
		char msg[4096 - 2*sizeof(uint32_t)];
		struct {
			uint16_t rows;
			uint16_t cols;
		} ws;
		uint32_t i;
		uint64_t l;
	} u;
} Packet;

/* receives a packet, which may arrive in parts */
typedef struct {
	Packet pkt;
	size_t len; /* bytes of pkt received so far */
} PacketReader;

enum PacketStatus {
	PACKET_ERROR,   /* the connection is lost or makes no sense */
	PACKET_PARTIAL, /* nothing more to read for now */
	PACKET_READY,   /* pkt is complete, until the next read */
};

/* bytes waiting until a file descriptor accepts them, buf[start, end) */
typedef struct {
	char *buf;
	size_t start, end, size;
} Queue;

typedef struct Client Client;
struct Client {
	int socket;
	PacketReader in;
	Queue out;
	int64_t progress; /* when the client last accepted output, see now_ms */
	bool disconnected; /* to be removed by the main loop */
	bool need_resize;  /* only used by the client process */
	bool replayed;    /* recorded output was sent, live output may follow */
	bool skip_output; /* pty output of this iteration was part of the replay */
	bool need_redraw; /* attached recently, force the application to redraw */
	bool exit_sent;
	size_t held; /* bytes at the end of in.pkt not passed on, see server_write_pty */
	Client *next;
};

typedef struct {
	Client *clients;
	int socket;
	int pty;
	Queue input; /* for the application, which may not be reading it */
	int exit_status;             /* -1 while the application runs */
	int64_t exit_due;            /* see EXIT_DRAIN_MS, 0 while it runs */
	size_t exit_output;          /* output read since it ended */
	struct termios term;
	struct winsize winsize;
	pid_t pid;
	volatile sig_atomic_t running;
	const char *name;
	const char *session_name;
	char host[255];
	bool read_pty;               /* a client has connected */
	Replay replay;
	bool resize_pending;         /* second step of a forced redraw */
	struct winsize resize_ws;
	int64_t resize_due;          /* see now_ms */
} Server;

static Server server = { .running = true, .exit_status = -1, .host = "@localhost" };
static Client client;
static struct termios orig_term, cur_term;
static bool has_term;

static struct sockaddr_un sockaddr = {
	.sun_family = AF_UNIX,
};

/* The folder of the sessions, once found. It is not looked for again: a client
 * which found another one after it had created a session would not find that. */
static char session_dir[sizeof sockaddr.sun_path];

static bool set_socket_name(struct sockaddr_un *addr, const char *name);
static void die(const char *s);
__attribute__((format(printf, 1, 2)))
static void info(const char *str, ...);

#include "debug.c"

static inline size_t packet_header_size(void) {
	return offsetof(Packet, u);
}

static size_t packet_size(Packet *pkt) {
	return packet_header_size() + pkt->len;
}

/* Whether a call failed as the system has no memory or file descriptors left at
 * the moment. That must not end a session: the call is made again, after a
 * pause as it may take a while. */
static bool is_shortage(int error) {
	return error == ENOMEM || error == ENOBUFS || error == EMFILE || error == ENFILE;
}

static void shortage_pause(void) {
	poll(NULL, 0, 10);
}

static ssize_t write_all(int fd, const char *buf, size_t len) {
	debug("write_all(%zu)\n", len);
	size_t done = 0;
	while (done < len) {
		ssize_t res = write(fd, buf + done, len - done);
		if (res < 0) {
			if (errno == EAGAIN || errno == EWOULDBLOCK) {
				poll(&(struct pollfd){ .fd = fd, .events = POLLOUT }, 1, -1);
				continue;
			}
			if (errno == EINTR)
				continue;
			if (is_shortage(errno)) {
				shortage_pause();
				continue;
			}
			return -1;
		}
		if (res == 0)
			break;
		done += (size_t)res;
	}
	return (ssize_t)done;
}

static ssize_t read_all(int fd, char *buf, size_t len) {
	debug("read_all(%zu)\n", len);
	size_t done = 0;
	while (done < len) {
		ssize_t res = read(fd, buf + done, len - done);
		if (res < 0) {
			if (errno == EINTR)
				continue;
			return -1;
		}
		if (res == 0)
			break;
		done += (size_t)res;
	}
	return (ssize_t)done;
}

/* Reads the next packet, or as much of it as there is. On a blocking socket
 * it waits for all of it. */
static enum PacketStatus recv_packet(int socket, PacketReader *in) {
	for (;;) {
		size_t size = packet_header_size();
		if (in->len >= size) {
			if (in->pkt.len > sizeof(in->pkt.u.msg))
				return PACKET_ERROR;
			size = packet_size(&in->pkt);
			if (in->len == size) {
				in->len = 0;
				return PACKET_READY;
			}
		}
		ssize_t res = read(socket, (char*)&in->pkt + in->len, size - in->len);
		if (res == -1 && errno == EINTR)
			continue;
		if (res == -1 && (errno == EAGAIN || errno == EWOULDBLOCK))
			return PACKET_PARTIAL;
		if (res <= 0)
			return PACKET_ERROR;
		in->len += (size_t)res;
	}
}

static size_t queue_len(const Queue *q) {
	return q->end - q->start;
}

static void queue_clear(Queue *q) {
	free(q->buf);
	memset(q, 0, sizeof *q);
}

static bool queue_add(Queue *q, const char *buf, size_t len) {
	if (q->size - q->end < len && q->start > 0) {
		memmove(q->buf, q->buf + q->start, queue_len(q));
		q->end -= q->start;
		q->start = 0;
	}
	if (q->size - q->end < len) {
		size_t size = q->size ? q->size : sizeof(Packet);
		while (size - q->end < len)
			size *= 2;
		char *p = realloc(q->buf, size);
		if (!p)
			return false;
		q->buf = p;
		q->size = size;
	}
	memcpy(q->buf + q->end, buf, len);
	q->end += len;
	return true;
}

/* Writes as much as the (non-blocking) fd accepts now. Returns how much that
 * was, -1 if writing failed. */
static ssize_t write_some(int fd, const char *buf, size_t len) {
	size_t done = 0;
	while (done < len) {
		ssize_t res = write(fd, buf + done, len - done);
		if (res == -1 && errno == EINTR)
			continue;
		if (res == -1 && (errno == EAGAIN || errno == EWOULDBLOCK))
			break;
		if (res == -1 && is_shortage(errno)) {
			shortage_pause();
			break;
		}
		if (res <= 0)
			return -1;
		done += (size_t)res;
	}
	return (ssize_t)done;
}

/* writes as much as fd accepts now, returns false if writing failed */
static bool queue_flush(Queue *q, int fd) {
	if (queue_len(q) == 0)
		return true;
	ssize_t n = write_some(fd, q->buf + q->start, queue_len(q));
	if (n == -1)
		return false;
	q->start += (size_t)n;
	if (queue_len(q) == 0)
		queue_clear(q);
	return true;
}

/* Writes buf after what is already queued, and queues what fd does not accept
 * now: memory is only needed for that. Returns how much of buf was taken, less
 * than all if there is no memory, -1 if writing failed. */
static ssize_t queue_write(Queue *q, int fd, const char *buf, size_t len) {
	ssize_t n = 0;
	if (!queue_flush(q, fd) || (queue_len(q) == 0 && (n = write_some(fd, buf, len)) == -1))
		return -1;
	size_t done = (size_t)n;
	return done < len && queue_add(q, buf + done, len - done) ? (ssize_t)len : n;
}

/* milliseconds of a clock which only moves forward */
static int64_t now_ms(void) {
	struct timespec now;
	clock_gettime(CLOCK_MONOTONIC, &now);
	return (int64_t)now.tv_sec * 1000 + now.tv_nsec / 1000000;
}

/* the address of a socket, without what is not used of its path */
static socklen_t sockaddr_len(const struct sockaddr_un *addr) {
	return (socklen_t)(offsetof(struct sockaddr_un, sun_path) + strlen(addr->sun_path) + 1);
}

/* FD_SET and FD_ISSET, whose macros convert between signed and unsigned */
static void fds_add(int fd, fd_set *set, int *max) {
	FD_SET((unsigned int)fd, set);
	if (fd > *max)
		*max = fd;
}

static bool fds_has(int fd, const fd_set *set) {
	return FD_ISSET((unsigned int)fd, set);
}

#include "client.c"
#include "server.c"

static void info(const char *str, ...) {
	va_list ap;
	va_start(ap, str);
	if (str) {
		fprintf(stderr, "%s: %s: ", server.name, server.session_name);
		vfprintf(stderr, str, ap);
		fprintf(stderr, "\r\n");
		fflush(stderr);
	}
	va_end(ap);
}

static void die(const char *s) {
	perror(s);
	exit(EXIT_FAILURE);
}

static void usage(void) {
	fprintf(stderr, "usage: attach [-v] [name [command ...]]\n");
	exit(EXIT_FAILURE);
}

__attribute__((format(printf, 3, 4)))
static bool xsnprintf(char *buf, size_t size, const char *fmt, ...) {
	va_list ap;
	if (size > INT_MAX)
		return false;
	va_start(ap, fmt);
	int n = vsnprintf(buf, size, fmt, ap);
	va_end(ap);
	if (n < 0)
		return false;
	if ((size_t)n >= size) {
		errno = ENAMETOOLONG;
		return false;
	}
	return true;
}

/* How long a server has to say that it is there. It does so at once, unless it
 * is stopped or stuck. */
#define SESSION_TIMEOUT_MS 2000

/* never waits: errno is EAGAIN if too many others wait for the server, see
 * is_busy */
static int session_connect(const char *name) {
	int fd;
	struct stat sb;
	if (!set_socket_name(&sockaddr, name) || (fd = socket(AF_UNIX, SOCK_STREAM, 0)) == -1)
		return -1;
	if (set_non_blocking(fd) == -1 ||
	    connect(fd, (struct sockaddr*)&sockaddr, sockaddr_len(&sockaddr)) == -1) {
		int error = errno;
		if (error == ECONNREFUSED && stat(sockaddr.sun_path, &sb) == 0 && S_ISSOCK(sb.st_mode))
			unlink(sockaddr.sun_path);
		close(fd);
		errno = error;
		return -1;
	}
	return fd;
}

/* whether connecting to a session failed in a way which may pass */
static bool is_busy(int error) {
	return error == EAGAIN || error == EWOULDBLOCK || is_shortage(error);
}

/* asks a session for the pid of its server */
typedef struct {
	const char *name;
	struct stat sb;
	int fd; /* -1 not connected */
	PacketReader in;
	pid_t pid; /* 0 there is no such session, -1 no answer */
} SessionQuery;

/* goes on as far as possible without waiting, returns whether that was all */
static bool session_ask(SessionQuery *q) {
	if (q->fd == -1 && (q->fd = session_connect(q->name)) == -1) {
		if (is_busy(errno))
			return false;
		q->pid = 0;
		return true;
	}
	enum PacketStatus status = recv_packet(q->fd, &q->in);
	if (status == PACKET_PARTIAL)
		return false;
	q->pid = status == PACKET_READY && q->in.pkt.type == MSG_PID ? (pid_t)q->in.pkt.u.l : 0;
	close(q->fd);
	q->fd = -1;
	return true;
}

/* All are asked at once and share the time limit: however many servers are
 * stuck, the others have all of it to answer. */
static void sessions_ask(SessionQuery *queries, size_t n) {
	int64_t due = now_ms() + SESSION_TIMEOUT_MS;
	for (;;) {
		bool all = true;
		for (SessionQuery *q = queries; q < queries + n; q++) {
			if (q->pid == -1 && !session_ask(q))
				all = false;
		}
		if (all || now_ms() >= due)
			break;
		poll(NULL, 0, 1);
	}
	for (SessionQuery *q = queries; q < queries + n; q++) {
		if (q->fd != -1)
			close(q->fd);
	}
}

/* the pid of the session's server, 0 if there is none, -1 if it is stuck */
static pid_t session_exists(const char *name) {
	SessionQuery q = { .name = name, .fd = -1, .pid = -1 };
	sessions_ask(&q, 1);
	return q.pid;
}

static bool create_socket_dir(struct sockaddr_un *addr) {
	if (session_dir[0]) {
		memcpy(addr->sun_path, session_dir, sizeof session_dir);
		return true;
	}

	addr->sun_path[0] = '\0';
	const size_t maxlen = sizeof(addr->sun_path);
	uid_t uid = getuid();
	/* A user without a name is fine, but one whose name can not be looked up
	 * now has sessions in a folder of that name. */
	struct passwd entry, *pw = NULL;
	char strings[4096];
	int error = getpwuid_r(uid, &entry, strings, sizeof strings, &pw);
	if (error) {
		errno = error;
		return false;
	}
	int socketfd = socket(AF_UNIX, SOCK_STREAM, 0);
	if (socketfd == -1)
		return false;

	for (unsigned int i = 0; i < countof(socket_dirs); i++) {
		struct stat sb;
		struct Dir *dir = &socket_dirs[i];
		bool ishome = false;
		if (dir->env) {
			dir->path = getenv(dir->env);
			ishome = !strcmp(dir->env, "HOME");
			if (ishome && (!dir->path || !dir->path[0]) && pw)
				dir->path = pw->pw_dir;
		}
		if (!dir->path || !dir->path[0])
			continue;
		if (!xsnprintf(addr->sun_path, maxlen, "%s/%s%s/", dir->path, ishome ? "." : "", server.name))
			continue;
		mode_t mask = umask(0);
		int r = mkdir(addr->sun_path, dir->personal ? S_IRWXU : S_IRWXU|S_IRWXG|S_IRWXO|S_ISVTX);
		umask(mask);
		if (r != 0 && errno != EEXIST)
			continue;
		if (lstat(addr->sun_path, &sb) != 0)
			continue;
		if (!S_ISDIR(sb.st_mode)) {
			errno = ENOTDIR;
			continue;
		}

		size_t dirlen = strlen(addr->sun_path);
		if (!dir->personal) {
			/* create subdirectory only accessible to user */
			if (pw && !xsnprintf(addr->sun_path+dirlen, maxlen-dirlen, "%s/", pw->pw_name))
				continue;
			if (!pw && !xsnprintf(addr->sun_path+dirlen, maxlen-dirlen, "%d/", uid))
				continue;
			if (mkdir(addr->sun_path, S_IRWXU) != 0 && errno != EEXIST)
				continue;
			if (lstat(addr->sun_path, &sb) != 0)
				continue;
			if (!S_ISDIR(sb.st_mode)) {
				errno = ENOTDIR;
				continue;
			}
			dirlen = strlen(addr->sun_path);
		}

		if (sb.st_uid != uid || sb.st_mode & (S_IRWXG|S_IRWXO)) {
			errno = EACCES;
			continue;
		}

		if (!xsnprintf(addr->sun_path+dirlen, maxlen-dirlen, ".attach-%d", getpid()))
			continue;

		if (bind(socketfd, (struct sockaddr*)addr, sockaddr_len(addr)) == -1)
			continue;
		unlink(addr->sun_path);
		close(socketfd);
		addr->sun_path[dirlen] = '\0';
		memcpy(session_dir, addr->sun_path, sizeof session_dir);
		return true;
	}

	close(socketfd);
	return false;
}

/* Also sets the environment variables the application finds: the server
 * inherits them from the client which creates the session. */
static bool set_socket_name(struct sockaddr_un *addr, const char *name) {
	const size_t maxlen = sizeof(addr->sun_path);

	/* names are file names in the socket directory, never paths */
	if (!name[0] || strchr(name, '/') || !strcmp(name, ".") || !strcmp(name, "..")) {
		errno = EINVAL;
		return false;
	}
	if (!create_socket_dir(addr))
		return false;
	if (strlen(addr->sun_path) + strlen(name) + strlen(server.host) >= maxlen) {
		errno = ENAMETOOLONG;
		return false;
	}
	strncat(addr->sun_path, name, maxlen - strlen(addr->sun_path) - 1);
	strncat(addr->sun_path, server.host, maxlen - strlen(addr->sun_path) - 1);

	return setenv("ATTACH_SESSION", name, 1) == 0 && setenv("ATTACH_SOCKET", addr->sun_path, 1) == 0;
}

static bool create_session(const char *name, char * const argv[]) {
	/* this uses the well known double fork strategy as described in section 1.7 of
	 *
	 *  http://www.faqs.org/faqs/unix-faq/programmer/faq/
	 *
	 * pipes are used for synchronization and error reporting i.e. the child sets
	 * the close on exec flag before calling execvp(3) the parent blocks on a read(2)
	 * in case of failure the error message is written to the pipe, success is
	 * indicated by EOF on the pipe.
	 */
	int client_pipe[2], server_pipe[2];
	pid_t pid;
	char errormsg[255];
	struct sigaction sa;

	pid_t existing = session_exists(name);
	if (existing) {
		errno = existing == -1 ? ETIMEDOUT : EADDRINUSE;
		return false;
	}

	if (pipe(client_pipe) == -1)
		return false;
	if ((server.socket = server_create_socket(name)) == -1)
		return false;

	switch ((pid = fork())) {
	case 0: /* child process */
		setsid();
		close(client_pipe[0]);
		switch (fork()) {
		case 0: /* child process */
			if (pipe(server_pipe) == -1) {
				snprintf(errormsg, sizeof(errormsg), "server-pipe: %s\n", strerror(errno));
				write_all(client_pipe[1], errormsg, strlen(errormsg));
				close(client_pipe[1]);
				_exit(EXIT_FAILURE);
			}
			sa.sa_flags = 0;
			sigemptyset(&sa.sa_mask);
			sa.sa_handler = server_pty_died_handler;
			sigaction(SIGCHLD, &sa, NULL);
			switch (server.pid = forkpty(&server.pty, NULL, has_term ? &server.term : NULL, &server.winsize)) {
			case 0: /* child = user application process */
				close(server.socket);
				close(server_pipe[0]);
				if (fcntl(client_pipe[1], F_SETFD, FD_CLOEXEC) == 0 &&
				    fcntl(server_pipe[1], F_SETFD, FD_CLOEXEC) == 0)
					execvp(argv[0], argv);
				snprintf(errormsg, sizeof(errormsg), "server-execvp: %s: %s\n",
						 argv[0], strerror(errno));
				write_all(client_pipe[1], errormsg, strlen(errormsg));
				write_all(server_pipe[1], errormsg, strlen(errormsg));
				close(client_pipe[1]);
				close(server_pipe[1]);
				_exit(EXIT_FAILURE);
				break;
			case -1: /* forkpty failed */
				snprintf(errormsg, sizeof(errormsg), "server-forkpty: %s\n", strerror(errno));
				write_all(client_pipe[1], errormsg, strlen(errormsg));
				close(client_pipe[1]);
				close(server_pipe[0]);
				close(server_pipe[1]);
				_exit(EXIT_FAILURE);
				break;
			default: /* parent = server process */
				atexit(server_atexit_handler);
				sa.sa_handler = server_sigterm_handler;
				sigaction(SIGTERM, &sa, NULL);
				sigaction(SIGINT, &sa, NULL);
				sa.sa_handler = server_sigusr1_handler;
				sigaction(SIGUSR1, &sa, NULL);
				sa.sa_handler = SIG_IGN;
				sigaction(SIGPIPE, &sa, NULL);
				sigaction(SIGHUP, &sa, NULL);
				if (chdir("/") == -1)
					_exit(EXIT_FAILURE);
			#ifdef NDEBUG
				int fd = open("/dev/null", O_RDWR);
				if (fd != -1) {
					dup2(fd, STDIN_FILENO);
					dup2(fd, STDOUT_FILENO);
					dup2(fd, STDERR_FILENO);
					close(fd);
				}
			#endif /* NDEBUG */
				close(client_pipe[1]);
				close(server_pipe[1]);
				if (read_all(server_pipe[0], errormsg, sizeof(errormsg)) > 0)
					_exit(EXIT_FAILURE);
				close(server_pipe[0]);
				if (set_non_blocking(server.pty) == -1)
					_exit(EXIT_FAILURE);
				server_mainloop();
				break;
			}
			break;
		case -1: /* fork failed */
			snprintf(errormsg, sizeof(errormsg), "server-fork: %s\n", strerror(errno));
			write_all(client_pipe[1], errormsg, strlen(errormsg));
			close(client_pipe[1]);
			_exit(EXIT_FAILURE);
			break;
		default: /* parent = intermediate process */
			close(client_pipe[1]);
			_exit(EXIT_SUCCESS);
			break;
		}
		break;
	case -1: { /* fork failed */
		int error = errno;
		unlink(sockaddr.sun_path);
		errno = error;
		return false;
	}
	default: /* parent = client process */
		close(client_pipe[1]);
		while (waitpid(pid, NULL, 0) == -1 && errno == EINTR);
		ssize_t len = read_all(client_pipe[0], errormsg, sizeof(errormsg));
		if (len > 0) {
			write_all(STDERR_FILENO, errormsg, (size_t)len);
			unlink(sockaddr.sun_path);
			exit(EXIT_FAILURE);
		}
		close(client_pipe[0]);
	}
	return true;
}

/* Returns false if there is no such session, true once detached. Exits
 * with the command's exit status if the session has ended, and with
 * EXIT_FAILURE if the connection to it was lost. */
static bool attach_session(const char *name) {
	if (server.socket > 0)
		close(server.socket);
	int64_t due = now_ms() + SESSION_TIMEOUT_MS;
	while ((server.socket = session_connect(name)) == -1) {
		if (!is_busy(errno) || now_ms() >= due)
			return false;
		shortage_pause();
	}

	struct sigaction sa;
	sa.sa_flags = 0;
	sigemptyset(&sa.sa_mask);
	sa.sa_handler = client_sigwinch_handler;
	sigaction(SIGWINCH, &sa, NULL);
	sa.sa_handler = client_sigterm_handler;
	sigaction(SIGTERM, &sa, NULL);
	sa.sa_flags = (int)SA_RESETHAND;
	sa.sa_handler = client_crash_handler;
	sigaction(SIGILL, &sa, NULL);
	sigaction(SIGSEGV, &sa, NULL);
	sigaction(SIGBUS, &sa, NULL);
	sigaction(SIGABRT, &sa, NULL);
	sa.sa_flags = 0;
	sa.sa_handler = SIG_IGN;
	sigaction(SIGPIPE, &sa, NULL);

	client_setup_terminal();
	int status = client_mainloop();
	client_restore_terminal();
	if (status == -1) {
		info("detached");
	} else if (status == -EIO) {
		info("connection to the session lost");
		exit(EXIT_FAILURE);
	} else if (status == -EPIPE) {
		info("detached, the terminal takes no output");
		exit(EXIT_FAILURE);
	} else {
		exit(status);
	}

	return true;
}

/* whether this runs inside the session of the given name: its output would
 * be shown in the session, which is again output to show, without end.
 * Only the innermost session is known, so attaching to one session from
 * another which is itself shown in the first is not noticed. */
static bool session_is_own(const char *name) {
	const char *env = getenv("ATTACH_SOCKET");
	/* a copy, set_socket_name changes the variable */
	char own[sizeof sockaddr.sun_path];
	return env && xsnprintf(own, sizeof own, "%s", env) &&
	       set_socket_name(&sockaddr, name) && !strcmp(own, sockaddr.sun_path);
}

/* Length of the session name in the name of a socket, which ends in the host
 * as the folder may be shared by several. 0 if it is another host's. */
static size_t session_name_len(const char *file) {
	size_t len = strlen(file), hostlen = strlen(server.host);
	if (len <= hostlen || strcmp(file + len - hostlen, server.host))
		return 0;
	return len - hostlen;
}

static int session_filter(const struct dirent *d) {
	return session_name_len(d->d_name) > 0;
}

/* least recently used first, see server_mark_socket */
static int session_comparator(const struct dirent **a, const struct dirent **b) {
	struct stat sa = { 0 }, sb = { 0 };
	stat((*a)->d_name, &sa); /* one that is gone stays 0 */
	stat((*b)->d_name, &sb);
	if (sa.st_ctim.tv_sec != sb.st_ctim.tv_sec)
		return sa.st_ctim.tv_sec < sb.st_ctim.tv_sec ? -1 : 1;
	if (sa.st_ctim.tv_nsec != sb.st_ctim.tv_nsec)
		return sa.st_ctim.tv_nsec < sb.st_ctim.tv_nsec ? -1 : 1;
	return strcmp((*b)->d_name, (*a)->d_name);
}

static int list_session(void) {
	if (!create_socket_dir(&sockaddr))
		die("list-session");
	if (chdir(sockaddr.sun_path) == -1)
		die("list-session");
	struct dirent **namelist;
	int n = scandir(sockaddr.sun_path, &namelist, session_filter, session_comparator);
	if (n < 0)
		die("list-session");
	size_t count = 0;
	SessionQuery *queries = calloc((size_t)n + 1, sizeof *queries);
	if (!queries)
		die("list-session");
	for (int i = n; i-- > 0;) {
		SessionQuery *q = &queries[count];
		char *name = namelist[i]->d_name;
		if (stat(name, &q->sb) == -1 || !S_ISSOCK(q->sb.st_mode))
			continue;
		name[session_name_len(name)] = '\0';
		q->name = name;
		q->fd = q->pid = -1;
		count++;
	}
	sessions_ask(queries, count);

	printf("Active sessions (on host %s)\n", server.host+1);
	for (SessionQuery *q = queries; q < queries + count; q++) {
		char started[255], pid[32] = "-", status = ' ';
		if (q->pid == 0)
			continue;
		strftime(started, sizeof(started), "%a%t %F %T", localtime(&q->sb.st_mtime));
		if (q->pid == -1)
			status = '?';
		else if (q->sb.st_mode & S_IXUSR)
			status = '*';
		else if (q->sb.st_mode & S_IXGRP)
			status = '+';
		if (q->pid != -1)
			snprintf(pid, sizeof pid, "%jd", (intmax_t)q->pid);
		printf("%c %s\t%s\t%s\n", status, started, pid, q->name);
	}
	free(queries);
	while (n--)
		free(namelist[n]);
	free(namelist);
	return 0;
}

/* The server and the list change their working directory, and a program in a
 * session may too before it uses attach. */
static bool make_socket_dir_absolute(void) {
	char cwd[PATH_MAX], path[2 * PATH_MAX];
	const char *dir = getenv("ATTACH_SOCKET_DIR");
	if (!dir || !dir[0] || dir[0] == '/')
		return true;
	return getcwd(cwd, sizeof cwd) && xsnprintf(path, sizeof path, "%s/%s", cwd, dir) &&
	       setenv("ATTACH_SOCKET_DIR", path, 1) == 0;
}

int main(int argc, char *argv[]) {
	int opt;
	char **cmd = NULL;

	/* without a command run $ATTACH_CMD, else the user's shell */
	char sh[] = "/bin/sh", sh_command[] = "-c", default_shell[] = ATTACH_DEFAULT_SHELL;
	char *default_cmd[4] = { sh, sh_command, getenv("ATTACH_CMD"), NULL };
	if (!default_cmd[2] || !default_cmd[2][0]) {
		char *shell = getenv("SHELL");
		default_cmd[0] = shell && shell[0] ? shell : default_shell;
		default_cmd[1] = NULL;
	}

	server.name = basename(argv[0]);
	gethostname(server.host+1, sizeof(server.host) - 1);

	while ((opt = getopt(argc, argv, "v")) != -1) {
		switch (opt) {
		case 'v':
			puts("attach-"VERSION", a fork of abduco 0.6 © 2013-2018 Marc André Tanner");
			exit(EXIT_SUCCESS);
		default:
			usage();
		}
	}

	if (!make_socket_dir_absolute())
		die("socket-dir");

	/* without a session name list the sessions */
	if (optind >= argc)
		exit(list_session());
	const char *name = argv[optind];
	server.session_name = name;

	/* if yet more trailing arguments, they must be the command */
	if (optind + 1 < argc)
		cmd = &argv[optind + 1];
	else
		cmd = default_cmd;

	if (session_is_own(name)) {
		info("already inside this session (unset $ATTACH_SOCKET to attach anyway)");
		return EXIT_FAILURE;
	}

	if (tcgetattr(STDIN_FILENO, &orig_term) != -1) {
		server.term = orig_term;
		has_term = true;
	}

	if (ioctl(STDIN_FILENO, TIOCGWINSZ, &server.winsize) == -1) {
		server.winsize.ws_col = 80;
		server.winsize.ws_row = 25;
	}

	replay_init(&server.replay, REPLAY_BUFFER_SIZE);

	/* attach to the session, or create it if there is none */
	if (attach_session(name))
		return 0;
	if (!create_session(name, cmd))
		die("create-session");
	if (!attach_session(name))
		die("attach-session");

	return 0;
}
