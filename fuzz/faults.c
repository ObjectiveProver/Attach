/*
 * Copyright (c) 2026 Jaime Hernandez
 * ISC license, see LICENSE.
 *
 * What fuzzing does not reach: no memory, calls which fail or do only a part,
 * and signals at bad moments. A session is run again and again, client, server
 * and an application in it, and each time one call of one of them fails, or a
 * signal arrives just before it. Whatever happens:
 *
 *  - a session which has started goes on until its application ends
 *  - what is typed arrives, all of it and in order, or the client says that
 *    the connection is lost; the same for output
 *  - the client leaves the terminal as it was, and never hangs
 *  - nothing is left behind, not even after a session which could not start
 *
 *   faults [name]     only the faults whose name contains this
 *
 * Only for Linux, where the sessions left behind can be waited for. They are in
 * a folder of their own in /tmp, which is removed if nothing went wrong.
 */
#define _DEFAULT_SOURCE
#include <errno.h>
#include <fcntl.h>
#include <poll.h>
#include <pty.h>
#include <pwd.h>
#include <signal.h>
#include <stdarg.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <termios.h>
#include <time.h>
#include <unistd.h>
#include <utmp.h>
#include <sys/ioctl.h>
#include <sys/mman.h>
#include <sys/prctl.h>
#include <sys/resource.h>
#include <sys/select.h>
#include <sys/socket.h>
#include <sys/stat.h>
#include <sys/wait.h>

#define CALLS(X) \
	X(malloc) X(calloc) X(realloc) X(read) X(write) X(accept) X(pselect) X(poll) \
	X(ioctl) X(chmod) X(fcntl) X(tcsetattr) X(socket) X(connect) X(bind) X(listen) \
	X(pipe) X(fork) X(forkpty) X(chdir) X(setenv) X(getpwuid_r)

#define CALL_ID(name) CALL_##name,
enum Call { CALLS(CALL_ID) CALL_COUNT, ANY_CALL = CALL_COUNT };
#define CALL_NAME(name) #name,
static const char *call_names[] = { CALLS(CALL_NAME) "any" };

/* the process which creates the session is also its first client */
enum Role { CLIENT, MIDDLE, SERVER, APPLICATION, ROLE_COUNT };
static const char *role_names[] = { "client", "middle", "server", "application" };

/* besides the values of errno */
#define FAULT_PART   -1000 /* reads or writes a single byte */
#define FAULT_HIGH   -1001 /* a file descriptor which select can't wait for */
#define FAULT_SIGNAL -2000 /* minus the signal */

typedef struct {
	enum Role role;
	enum Call call;
	int error;
	int64_t ms;         /* the call goes on failing for this long */
	unsigned int first; /* the call which fails, counted from 1 */
} Fault;

/* shared with all processes of a session */
typedef struct {
	unsigned int calls[ROLE_COUNT][CALL_COUNT + 1];
	pid_t server;
	bool happened;
} Shared;

static Fault fault;
static Shared *shared;
static enum Role role;
static unsigned int calls[CALL_COUNT + 1];
static bool faults_enabled;
static int64_t fault_end;

static int64_t clock_ms(void) {
	struct timespec now;
	clock_gettime(CLOCK_MONOTONIC, &now);
	return (int64_t)now.tv_sec * 1000 + now.tv_nsec / 1000000;
}

/* counts a call, and tells whether it is to fail, with errno set */
static bool fails(enum Call call) {
	if (!faults_enabled || role == APPLICATION)
		return false;
	shared->calls[role][call] = ++calls[call];
	shared->calls[role][ANY_CALL] = ++calls[ANY_CALL];
	if (fault.role != role || (fault.call != call && fault.call != ANY_CALL))
		return false;
	unsigned int n = calls[fault.call];
	if (n == fault.first) {
		fault_end = clock_ms() + fault.ms;
		shared->happened = true;
		if (fault.error < FAULT_SIGNAL) {
			int errsv = errno;
			raise(FAULT_SIGNAL - fault.error);
			errno = errsv;
			return false;
		}
	} else if (n < fault.first || clock_ms() >= fault_end || fault.error < FAULT_SIGNAL) {
		return false;
	}
	errno = fault.error;
	return true;
}

static void enter_role(enum Role r) {
	role = r;
	memset(calls, 0, sizeof calls);
	if (r == SERVER)
		shared->server = getpid();
}

static void *faulty_malloc(size_t size) {
	return fails(CALL_malloc) ? NULL : malloc(size);
}

static void *faulty_calloc(size_t n, size_t size) {
	return fails(CALL_calloc) ? NULL : calloc(n, size);
}

static void *faulty_realloc(void *p, size_t size) {
	return fails(CALL_realloc) ? NULL : realloc(p, size);
}

static ssize_t faulty_read(int fd, void *buf, size_t len) {
	if (fails(CALL_read)) {
		if (errno != FAULT_PART)
			return -1;
		len = len > 0;
	}
	return read(fd, buf, len);
}

static ssize_t faulty_write(int fd, const void *buf, size_t len) {
	if (fails(CALL_write)) {
		if (errno != FAULT_PART)
			return -1;
		len = len > 0;
	}
	return write(fd, buf, len);
}

static int faulty_accept(int fd, struct sockaddr *addr, socklen_t *len) {
	if (!fails(CALL_accept))
		return accept(fd, addr, len);
	if (errno != FAULT_HIGH)
		return -1;
	int low = accept(fd, addr, len), high = fcntl(low, F_DUPFD, FD_SETSIZE);
	close(low);
	return high;
}

static int faulty_pselect(int n, fd_set *r, fd_set *w, fd_set *e, const struct timespec *t, const sigset_t *set) {
	return fails(CALL_pselect) ? -1 : pselect(n, r, w, e, t, set);
}

static int faulty_poll(struct pollfd *fds, nfds_t n, int timeout) {
	return fails(CALL_poll) ? -1 : poll(fds, n, timeout);
}

static int faulty_chmod(const char *path, mode_t mode) {
	return fails(CALL_chmod) ? -1 : chmod(path, mode);
}

static int faulty_fcntl(int fd, int cmd, int arg) {
	return fails(CALL_fcntl) ? -1 : fcntl(fd, cmd, arg);
}

static int faulty_tcsetattr(int fd, int action, const struct termios *term) {
	return fails(CALL_tcsetattr) ? -1 : tcsetattr(fd, action, term);
}

static int faulty_socket(int domain, int type, int protocol) {
	return fails(CALL_socket) ? -1 : socket(domain, type, protocol);
}

static int faulty_connect(int fd, const struct sockaddr *addr, socklen_t len) {
	return fails(CALL_connect) ? -1 : connect(fd, addr, len);
}

static int faulty_bind(int fd, const struct sockaddr *addr, socklen_t len) {
	return fails(CALL_bind) ? -1 : bind(fd, addr, len);
}

static int faulty_listen(int fd, int backlog) {
	return fails(CALL_listen) ? -1 : listen(fd, backlog);
}

static int faulty_pipe(int fd[2]) {
	return fails(CALL_pipe) ? -1 : pipe(fd);
}

static pid_t faulty_fork(void) {
	if (fails(CALL_fork))
		return -1;
	pid_t pid = fork();
	if (pid == 0 && faults_enabled)
		enter_role(role == CLIENT ? MIDDLE : SERVER);
	return pid;
}

static pid_t faulty_forkpty(int *pty, char *name, const struct termios *term, const struct winsize *ws) {
	if (fails(CALL_forkpty))
		return -1;
	pid_t pid = forkpty(pty, name, term, ws);
	if (pid == 0)
		role = APPLICATION;
	return pid;
}

static int faulty_chdir(const char *path) {
	return fails(CALL_chdir) ? -1 : chdir(path);
}

static int faulty_setenv(const char *name, const char *value, int replace) {
	return fails(CALL_setenv) ? -1 : setenv(name, value, replace);
}

static int faulty_getpwuid_r(uid_t uid, struct passwd *pw, char *buf, size_t size, struct passwd **result) {
	return fails(CALL_getpwuid_r) ? errno : getpwuid_r(uid, pw, buf, size, result);
}

int attach_main(int argc, char *argv[]);
#define main attach_main
#define malloc faulty_malloc
#define calloc faulty_calloc
#define realloc faulty_realloc
#define read faulty_read
#define write faulty_write
#define accept faulty_accept
#define pselect faulty_pselect
#define poll faulty_poll
/* the type of request depends on the C library */
#define ioctl(fd, request, arg) (fails(CALL_ioctl) ? -1 : ioctl(fd, request, arg))
#define chmod faulty_chmod
#define FCNTL_ARG(fd, cmd, arg, ...) faulty_fcntl(fd, cmd, arg)
#define fcntl(...) FCNTL_ARG(__VA_ARGS__, 0)
#define tcsetattr faulty_tcsetattr
#define socket(domain, type, protocol) faulty_socket(domain, type, protocol)
#define connect faulty_connect
#define bind faulty_bind
#define listen faulty_listen
#define pipe faulty_pipe
#define fork faulty_fork
#define forkpty faulty_forkpty
#define chdir faulty_chdir
#define setenv faulty_setenv
#define getpwuid_r faulty_getpwuid_r
#include "../attach.c"
#undef main
#undef malloc
#undef calloc
#undef realloc
#undef read
#undef write
#undef accept
#undef pselect
#undef poll
#undef ioctl
#undef chmod
#undef fcntl
#undef tcsetattr
#undef socket
#undef connect
#undef bind
#undef listen
#undef pipe
#undef fork
#undef forkpty
#undef chdir
#undef setenv
#undef getpwuid_r

/* The application: tells which lines it got. More than a terminal holds are
 * typed at once, so that they wait in all places where they can. */
#define LINES 150
#define LINE_FORMAT "<%06u........................................................>\n"
#define LINE_LEN 65
#define EXIT_STATUS 7

static int application(void) {
	struct termios term;
	char line[256];
	unsigned int next = 1, n;

	tcgetattr(STDIN_FILENO, &term);
	cfmakeraw(&term);
	tcsetattr(STDIN_FILENO, TCSANOW, &term);
	while (fgets(line, sizeof line, stdin)) {
		if (!strcmp(line, "ping\n")) {
			printf("(ready %u)\r\n", next);
		} else if (!strcmp(line, "quit\n")) {
			printf("(last words)\r\n");
			fflush(stdout);
			return EXIT_STATUS;
		} else if (sscanf(line, "<%u", &n) == 1 && strlen(line) == LINE_LEN) {
			if (n > next)
				printf("(lost %u)\r\n", next);
			else if (n == next)
				printf("(got %u) %s\r", next++, line);
		}
		fflush(stdout);
	}
	return EXIT_FAILURE;
}

/* a terminal and what the client showed in it */
typedef struct {
	int pty;
	pid_t client;
	struct termios term;
	char out[256 * 1024];
	size_t len, answered, parsed;
} Terminal;

static char problem[1024];

/* the first thing that went wrong */
__attribute__((format(printf, 1, 2)))
static bool wrong(const char *fmt, ...) {
	va_list ap;
	va_start(ap, fmt);
	if (!problem[0])
		vsnprintf(problem, sizeof problem, fmt, ap);
	va_end(ap);
	return false;
}

static void start_client(Terminal *t, bool faulty) {
	struct winsize ws = { .ws_row = 24, .ws_col = 80 };
	int tty;
	char program[] = "attach", name[] = "s", self[] = "/proc/self/exe", app[] = "application";
	char *argv[] = { program, name, self, app, NULL };

	memset(t, 0, sizeof *t);
	if (openpty(&t->pty, &tty, NULL, NULL, &ws) == -1)
		die("openpty");
	tcgetattr(tty, &t->term);
	fflush(NULL);
	t->client = fork();
	if (t->client == -1)
		die("fork");
	if (t->client == 0) {
		close(t->pty);
		login_tty(tty);
		faults_enabled = faulty;
		enter_role(CLIENT);
		exit(attach_main(4, argv));
	}
	/* kept open, the state of the terminal is looked at in the end */
	close(tty);
	fcntl(t->pty, F_SETFL, O_NONBLOCK);
}

/* where s starts in the output, looked for from there on */
static const char *find_output(const Terminal *t, size_t from, const char *s) {
	size_t len = strlen(s);
	for (; from + len <= t->len; from++) {
		if (!memcmp(t->out + from, s, len))
			return t->out + from;
	}
	return NULL;
}

/* takes what the client writes, and answers it as a terminal does */
static void read_output(Terminal *t) {
	ssize_t n;
	while (t->len < sizeof(t->out) - 1 && (n = read(t->pty, t->out + t->len, sizeof(t->out) - 1 - t->len)) > 0)
		t->len += (size_t)n;
	const char *query;
	while ((query = find_output(t, t->answered, "\033[c"))) {
		static const char answer[] = "\033[5;5R\033[?1;2c";
		if (write(t->pty, answer, sizeof(answer) - 1) == -1)
			wrong("terminal: %s", strerror(errno));
		t->answered = (size_t)(query + 3 - t->out);
	}
}

/* What the application said since the last call: whether it is ready, the last
 * line it got, whether it ended. Lines in between must not be missing. */
static bool read_answers(Terminal *t, unsigned int *next, bool *ready, bool *ended) {
	char *end;
	unsigned int n;
	while ((end = memchr(t->out + t->parsed, '\n', t->len - t->parsed))) {
		char *line = t->out + t->parsed;
		*end = '\0';
		t->parsed = (size_t)(end + 1 - t->out);
		char *said = strchr(line, '(');
		if (!said)
			continue;
		if (sscanf(said, "(ready %u)", &n) == 1) {
			*ready = true;
			*next = n;
		} else if (sscanf(said, "(got %u)", &n) == 1) {
			if (*ready && n != *next)
				return wrong("output lost: line %u after %u", n, *next - 1);
			*next = n + 1;
		} else if (sscanf(said, "(lost %u)", &n) == 1) {
			return wrong("input lost: line %u", n);
		} else if (!strncmp(said, "(last words)", 12)) {
			*ended = true;
		}
	}
	return true;
}

/* the settings of a terminal which matter to whoever uses it next */
static bool same_terminal(const struct termios *a, const struct termios *b) {
	return a->c_iflag == b->c_iflag && a->c_oflag == b->c_oflag && a->c_cflag == b->c_cflag &&
	       a->c_lflag == b->c_lflag;
}

/* One client from start to end. It types all lines from *next on, then ends
 * the application. Returns false if something went wrong, else how the client
 * ended in *status. */
static bool run_client(Terminal *t, unsigned int *next, bool *ended, bool *attached, int *status) {
	enum { START, PING, TYPE, DONE } state = START;
	int64_t due = clock_ms() + 8000;
	static char typed[LINES * LINE_LEN + 64];
	size_t len = 0, sent = 0;
	bool ready = false;
	pid_t pid = 0;

	*attached = false;
	for (;;) {
		struct pollfd pfd = { .fd = t->pty, .events = POLLIN };
		if (sent < len)
			pfd.events |= POLLOUT;
		if (poll(&pfd, 1, 20) > 0 && !(pfd.revents & (POLLIN | POLLOUT)))
			usleep(1000); /* the client has just ended */
		/* before its last output is read */
		if (pid == 0)
			pid = waitpid(t->client, status, WNOHANG);
		read_output(t);
		if (!read_answers(t, next, &ready, ended))
			break;
		if (pid != 0)
			break;
		if (clock_ms() > due) {
			wrong("client hangs, state %d, line %u", state, *next);
			break;
		}
		if (state == START && find_output(t, 0, "\033[H\033[2J")) {
			/* ends the line which an earlier client left unfinished */
			len = (size_t)sprintf(typed, "\nping\n");
			state = PING;
			*attached = true;
		} else if (state == PING && ready) {
			for (unsigned int i = *next; i <= LINES; i++)
				len += (size_t)sprintf(typed + len, LINE_FORMAT, i);
			state = TYPE;
		} else if (state == TYPE && *next > LINES) {
			len += (size_t)sprintf(typed + len, "quit\n");
			state = DONE;
		}
		if (sent < len) {
			ssize_t n = write(t->pty, typed + sent, len - sent);
			if (n > 0)
				sent += (size_t)n;
		}
	}
	if (pid == 0) {
		kill(t->client, SIGKILL);
		waitpid(t->client, status, 0);
		return false;
	}
	if (problem[0])
		return false;

	struct termios term;
	if (tcgetattr(t->pty, &term) == -1 || !same_terminal(&term, &t->term))
		return wrong("terminal left changed");
	if (WIFSIGNALED(*status)) {
		/* the same for a client which does not use the terminal yet */
		if (*attached || t->len > 0 || fault.error != FAULT_SIGNAL - WTERMSIG(*status))
			return wrong("client killed by signal %d", WTERMSIG(*status));
		*status = 128 + WTERMSIG(*status);
	} else {
		*status = WEXITSTATUS(*status);
	}
	return true;
}

/* every process which is left is a server, see PR_SET_CHILD_SUBREAPER */
static bool wait_server(int expected) {
	int64_t due = clock_ms() + 5000;
	int status;
	pid_t pid;
	while ((pid = waitpid(-1, &status, WNOHANG)) != -1 || errno == EINTR) {
		if (pid > 0 && pid == shared->server) {
			/* a signal before the session has started ends it */
			if (WIFSIGNALED(status) && (expected != -1 || fault.error != FAULT_SIGNAL - WTERMSIG(status)))
				return wrong("server killed by signal %d", WTERMSIG(status));
			if (WIFEXITED(status) && WEXITSTATUS(status) != expected && expected != -1)
				return wrong("server exit status %d", WEXITSTATUS(status));
		}
		if (clock_ms() > due)
			return wrong("server does not end");
		if (pid <= 0)
			usleep(1000);
	}
	return true;
}

/* removes the folders of a session, which only works if nothing is in them */
static bool remove_dirs(const char *dir) {
	char path[PATH_MAX];
	struct passwd *pw = getpwuid(getuid());
	const char *user = pw ? pw->pw_name : "";
	/* the second one is that of the home, used when the first can't be */
	const char *dirs[] = { "/attach/", user, "/attach", "", "/.attach", "", "", "" };
	for (size_t i = 0; i < countof(dirs); i += 2) {
		snprintf(path, sizeof path, "%s%s%s", dir, dirs[i], dirs[i+1]);
		if (rmdir(path) == -1 && errno != ENOENT)
			return wrong("%s: %s", path, strerror(errno));
	}
	return true;
}

/* Runs one session with the fault, in a process of its own. */
static bool run_session(const char *base) {
	static Terminal t;
	char dir[PATH_MAX / 2];
	unsigned int next = 1, before;
	bool ended = false, attached;
	int status = 0, server_status = EXIT_SUCCESS;

	snprintf(dir, sizeof dir, "%s/%d", base, (int)getpid());
	if (mkdir(dir, S_IRWXU) == -1)
		die("mkdir");
	setenv("ATTACH_SOCKET_DIR", dir, 1);
	setenv("HOME", dir, 1);
	unsetenv("ATTACH_SOCKET");
	prctl(PR_SET_CHILD_SUBREAPER, 1);

	bool terminates = fault.role == SERVER && fault.error == FAULT_SIGNAL - SIGTERM;
	/* a client may leave before it is told the exit status, the next one is */
	for (int clients = 0; status != EXIT_STATUS; clients++) {
		if (clients == 5)
			return wrong("the session can not be used");
		if (clients > 0)
			usleep((useconds_t)fault.ms * 1000 / 2); /* until it is over */
		before = next;
		start_client(&t, clients == 0);
		if (!run_client(&t, &next, &ended, &attached, &status))
			return false;
		close(t.pty);
		if (clients == 0 && !attached)
			server_status = -1; /* one which did not start may say so */
		if (terminates && shared->happened && status != EXIT_STATUS) {
			/* the only fault which is meant to end the session */
			if (status != EXIT_FAILURE)
				return wrong("client exit status %d", status);
			return wait_server(-1) && remove_dirs(dir);
		}
		if (clients > 0 && next < before)
			return wrong("session started again");
		if (!attached && status == EXIT_SUCCESS && fault.error != FAULT_SIGNAL - SIGTERM)
			return wrong("no session, but exit status 0");
	}
	if (!ended)
		return wrong("the end of the output is missing");
	/* it may also arrive when the session has just ended */
	if (terminates && shared->happened)
		server_status = -1;
	return wait_server(server_status) && remove_dirs(dir);
}

typedef struct {
	enum Role role;
	enum Call call;
	int error;
	int64_t ms;
	unsigned int most; /* only so many of the calls fail, one at a time */
} Kind;

#define SHORTAGE_MS 200

static const Kind kinds[] = {
	{ CLIENT, CALL_malloc,    ENOMEM, SHORTAGE_MS, 20 },
	{ CLIENT, CALL_realloc,   ENOMEM, SHORTAGE_MS, 20 },
	{ CLIENT, CALL_read,      EINTR, 0, 30 },
	{ CLIENT, CALL_read,      EAGAIN, 0, 30 },
	{ CLIENT, CALL_read,      FAULT_PART, 0, 60 },
	{ CLIENT, CALL_read,      FAULT_PART, 100, 10 },
	{ CLIENT, CALL_read,      EIO, 0, 30 },
	{ CLIENT, CALL_write,     EINTR, 0, 30 },
	{ CLIENT, CALL_write,     EAGAIN, 0, 30 },
	{ CLIENT, CALL_write,     FAULT_PART, 0, 60 },
	{ CLIENT, CALL_write,     ENOBUFS, SHORTAGE_MS, 30 },
	{ CLIENT, CALL_write,     EIO, 0, 30 },
	{ CLIENT, CALL_pselect,   EINTR, 0, 30 },
	{ CLIENT, CALL_pselect,   ENOMEM, SHORTAGE_MS, 20 },
	{ CLIENT, CALL_poll,      EINTR, 0, 10 },
	{ CLIENT, CALL_poll,      ENOMEM, 0, 10 },
	{ CLIENT, CALL_ioctl,     EIO, 0, 10 },
	{ CLIENT, CALL_fcntl,     EBADF, 0, 10 },
	{ CLIENT, CALL_tcsetattr, EINTR, 0, 10 },
	{ CLIENT, CALL_socket,    EMFILE, 0, 20 },
	{ CLIENT, CALL_connect,   EINTR, 0, 10 },
	{ CLIENT, CALL_connect,   EAGAIN, 0, 10 },
	{ CLIENT, CALL_bind,      EACCES, 0, 20 },
	{ CLIENT, CALL_listen,    EADDRINUSE, 0, 10 },
	{ CLIENT, CALL_pipe,      EMFILE, 0, 10 },
	{ CLIENT, CALL_fork,      EAGAIN, 0, 10 },
	{ CLIENT, CALL_setenv,    ENOMEM, 0, 10 },
	{ CLIENT, CALL_getpwuid_r, ENOMEM, 0, 10 },
	{ CLIENT, ANY_CALL,       FAULT_SIGNAL - SIGWINCH, 0, 80 },
	{ CLIENT, ANY_CALL,       FAULT_SIGNAL - SIGTERM, 0, 150 },
	{ MIDDLE, CALL_fork,      EAGAIN, 0, 10 },
	{ SERVER, CALL_malloc,    ENOMEM, SHORTAGE_MS, 20 },
	{ SERVER, CALL_calloc,    ENOMEM, SHORTAGE_MS, 20 },
	{ SERVER, CALL_realloc,   ENOMEM, 0, 60 },
	{ SERVER, CALL_realloc,   ENOMEM, SHORTAGE_MS, 60 },
	{ SERVER, CALL_read,      EINTR, 0, 60 },
	{ SERVER, CALL_read,      EAGAIN, 0, 60 },
	{ SERVER, CALL_read,      FAULT_PART, 0, 60 },
	{ SERVER, CALL_read,      FAULT_PART, 100, 10 },
	{ SERVER, CALL_write,     EINTR, 0, 60 },
	{ SERVER, CALL_write,     EAGAIN, 0, 60 },
	{ SERVER, CALL_write,     FAULT_PART, 0, 60 },
	{ SERVER, CALL_write,     FAULT_PART, 100, 10 },
	{ SERVER, CALL_write,     ENOBUFS, 0, 60 },
	{ SERVER, CALL_write,     ENOMEM, SHORTAGE_MS, 60 },
	{ SERVER, CALL_accept,    EMFILE, SHORTAGE_MS, 10 },
	{ SERVER, CALL_accept,    ECONNABORTED, 0, 10 },
	{ SERVER, CALL_accept,    FAULT_HIGH, 0, 10 },
	{ SERVER, CALL_pselect,   EINTR, 0, 60 },
	{ SERVER, CALL_pselect,   ENOMEM, SHORTAGE_MS, 60 },
	{ SERVER, CALL_ioctl,     EIO, 0, 10 },
	{ SERVER, CALL_chmod,     EACCES, 0, 10 },
	{ SERVER, CALL_fcntl,     EBADF, 0, 10 },
	{ SERVER, CALL_pipe,      EMFILE, 0, 10 },
	{ SERVER, CALL_forkpty,   EAGAIN, 0, 10 },
	{ SERVER, CALL_chdir,     EACCES, 0, 10 },
	{ SERVER, ANY_CALL,       FAULT_SIGNAL - SIGCHLD, 0, 80 },
	{ SERVER, ANY_CALL,       FAULT_SIGNAL - SIGUSR1, 0, 80 },
	{ SERVER, ANY_CALL,       FAULT_SIGNAL - SIGHUP, 0, 80 },
	{ SERVER, ANY_CALL,       FAULT_SIGNAL - SIGTERM, 0, 80 },
};

static const char *kind_name(const Kind *k) {
	static char name[128];
	char what[64];
	if (k->error < FAULT_SIGNAL)
		snprintf(what, sizeof what, "signal %s", strsignal(FAULT_SIGNAL - k->error));
	else
		snprintf(what, sizeof what, "%s", k->error == FAULT_PART ? "one byte only" :
		         k->error == FAULT_HIGH ? "high descriptor" : strerror(k->error));
	snprintf(name, sizeof name, "%s %s %s%s", role_names[k->role], call_names[k->call], what,
	         k->ms ? " for a while" : "");
	return name;
}

typedef struct {
	const Kind *kind;
	unsigned int first;
	bool happened;
	char problem[sizeof problem];
} Job;

/* runs jobs until there are none left */
static void work(Job *jobs, unsigned int count, unsigned int *taken, const char *base) {
	unsigned int i;
	while ((i = __sync_fetch_and_add(taken, 1)) < count) {
		pid_t pid = fork();
		if (pid == -1)
			die("fork");
		if (pid == 0) {
			setpgid(0, 0);
			shared = mmap(NULL, sizeof *shared, PROT_READ|PROT_WRITE, MAP_SHARED|MAP_ANONYMOUS, -1, 0);
			if (shared == MAP_FAILED)
				die("mmap");
			fault = (Fault){ jobs[i].kind->role, jobs[i].kind->call, jobs[i].kind->error,
			                 jobs[i].kind->ms, jobs[i].first };
			if (!run_session(base)) {
				memcpy(jobs[i].problem, problem, sizeof problem);
				if (shared->server > 0)
					kill(shared->server, SIGKILL);
			}
			jobs[i].happened = shared->happened;
			_exit(0);
		}
		int status;
		waitpid(pid, &status, 0);
		if (status != 0)
			snprintf(jobs[i].problem, sizeof jobs[i].problem, "the test itself failed");
	}
}

static int report(const Job *jobs, unsigned int count) {
	int failed = 0;
	for (unsigned int i = 0; i < count;) {
		const Kind *kind = jobs[i].kind;
		unsigned int runs = 0, happened = 0, bad = 0;
		const Job *example = NULL;
		for (; i < count && jobs[i].kind == kind; i++) {
			runs++;
			happened += jobs[i].happened;
			if (jobs[i].problem[0]) {
				bad++;
				if (!example)
					example = &jobs[i];
			}
		}
		printf("%-60s %3u of %3u happened", kind_name(kind), happened, runs);
		if (example)
			printf(", %u WRONG, call %u: %s", bad, example->first, example->problem);
		printf("\n");
		failed += bad > 0;
	}
	return failed;
}

static void *map(size_t size) {
	void *p = mmap(NULL, size, PROT_READ|PROT_WRITE, MAP_SHARED|MAP_ANONYMOUS, -1, 0);
	if (p == MAP_FAILED)
		die("mmap");
	return p;
}

int main(int argc, char *argv[]) {
	char base[] = "/tmp/attach-faults-XXXXXX";
	static Job none;

	if (argc == 2 && !strcmp(argv[1], "application"))
		return application();
	signal(SIGPIPE, SIG_IGN);
	struct rlimit files = { .rlim_cur = 0 };
	getrlimit(RLIMIT_NOFILE, &files);
	files.rlim_cur = files.rlim_max < 2 * FD_SETSIZE ? files.rlim_max : 2 * FD_SETSIZE;
	setrlimit(RLIMIT_NOFILE, &files);
	if (!mkdtemp(base))
		die("mkdtemp");

	/* without a fault, to see that all works and how often each call is made */
	shared = map(sizeof *shared);
	fault.role = ROLE_COUNT;
	pid_t pid = fork();
	if (pid == 0) {
		if (!run_session(base))
			fprintf(stderr, "without any fault: %s\n", problem);
		_exit(problem[0] != 0);
	}
	int status;
	if (pid == -1 || waitpid(pid, &status, 0) == -1 || status != 0) {
		rmdir(base);
		return EXIT_FAILURE;
	}

	unsigned int count = 0, *taken = map(sizeof *taken);
	Job *jobs = map(countof(kinds) * 256 * sizeof none);
	for (size_t i = 0; i < countof(kinds); i++) {
		const Kind *k = &kinds[i];
		if (argc == 2 && !strstr(kind_name(k), argv[1]))
			continue;
		/* a few more than there were, as it is never quite the same */
		unsigned int n = shared->calls[k->role][k->call] + 2;
		for (unsigned int first = 1; first <= n && first <= k->most; first++)
			jobs[count++] = (Job){ .kind = k, .first = first };
	}

	/* most of the time is spent waiting */
	long workers = 3 * sysconf(_SC_NPROCESSORS_ONLN);
	for (long i = 0; i < workers; i++) {
		pid = fork();
		if (pid == 0) {
			work(jobs, count, taken, base);
			_exit(0);
		}
	}
	while (wait(NULL) > 0 || errno == EINTR);
	if (rmdir(base) == -1)
		printf("what was left behind is in %s\n", base);

	int failed = report(jobs, count);
	printf("%u sessions, %d kinds of faults went wrong\n", count, failed);
	return failed ? EXIT_FAILURE : EXIT_SUCCESS;
}
