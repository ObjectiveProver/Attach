VERSION = 0.1

CFLAGS_STD ?= -std=c99 -D_POSIX_C_SOURCE=200809L -D_XOPEN_SOURCE=700 -DNDEBUG
CFLAGS_STD += -DVERSION=\"${VERSION}\"

LDFLAGS_STD ?= -lc -lutil

STRIP ?= strip
INSTALL ?= install

PREFIX ?= /usr/local
SHAREDIR ?= ${PREFIX}/share
MANPREFIX ?= ${SHAREDIR}/man

# the zsh completion is installed only when zsh is the login shell, under
# sudo that of the user who ran sudo; packagers can pass LOGIN_SHELL=zsh
LOGIN_SHELL := $(shell s=; test -n "$$SUDO_USER" && \
	s=$$(getent passwd "$$SUDO_USER" | cut -d: -f7); echo "$${s:-$$SHELL}")
ZSH_COMPLETION = $(if $(filter zsh,$(notdir ${LOGIN_SHELL})),${DESTDIR}${SHAREDIR}/zsh/site-functions/_attach)

SRC = attach.c
# the release binary, kept in the repository so it can be installed by copying
BIN = bin/attach

all: ${BIN}

# Self-contained binary which runs on any x86-64 Linux, needs musl-gcc
# (Debian/Ubuntu: musl-tools). glibc is not used because its static
# getpwuid still loads shared NSS modules at runtime.
CC_STATIC ?= musl-gcc
# hardening: stack protector, position independent (static-pie, the load
# address is randomized) and read-only relocations
CFLAGS_STATIC ?= -Os -pipe -ffunction-sections -fdata-sections -fPIE -fstack-protector-all
LDFLAGS_STATIC ?= -static-pie -Wl,--gc-sections -Wl,-z,now -Wl,-z,relro

${BIN}: *.c
	@mkdir -p bin
	${CC_STATIC} ${CFLAGS_STATIC} ${CFLAGS_STD} ${SRC} \
		${LDFLAGS_STATIC} ${LDFLAGS_STD} -o $@
	${STRIP} $@

static: ${BIN}

# ./attach with debug output on stderr, for development
CFLAGS_DEBUG ?= -UNDEBUG -O0 -g -Wall -Wextra -pedantic -Wno-unused-parameter -Wno-sign-compare

debug: *.c
	${CC_STATIC} ${CFLAGS_STD} ${CFLAGS_DEBUG} ${SRC} -static ${LDFLAGS_STD} -o attach

# needs a terminal whose input stays open (see testsuite.sh), sessions are
# kept apart from the real ones
test: ${BIN}
	@dir=$$(mktemp -d) && ATTACH_SOCKET_DIR=$$dir ./testsuite.sh ./${BIN}; \
		status=$$?; rm -rf "$$dir"; exit $$status

clean:
	@echo cleaning
	@rm -f attach attach-*.tar.gz

dist: clean
	@echo creating dist tarball
	@git archive --prefix=attach-${VERSION}/ -o attach-${VERSION}.tar.gz HEAD

installdirs:
	@${INSTALL} -d ${DESTDIR}${PREFIX}/bin \
		${DESTDIR}${MANPREFIX}/man1

# copies the already built binary, it never builds, and the zsh completion
# when zsh is the login shell. Asks once before replacing installed files,
# without a terminal (scripts, packaging) they are replaced
install: installdirs
	@test -x ${BIN} || { echo "${BIN} is missing, run make first"; exit 1; }
	@existing=; \
	for f in ${DESTDIR}${PREFIX}/bin/attach ${DESTDIR}${PREFIX}/bin/attach-picker \
		${DESTDIR}${MANPREFIX}/man1/attach.1 ${ZSH_COMPLETION}; do \
		test -e "$$f" && existing="$$existing $$f"; \
	done; \
	if test -n "$$existing" && test -t 0; then \
		echo "already installed:$$existing"; \
		printf 'replace them? [Y/n] '; \
		read answer; \
		case "$$answer" in [nN]*) echo "nothing installed"; exit 1;; esac; \
	fi
	@echo installing attach and attach-picker to ${DESTDIR}${PREFIX}/bin
	@${INSTALL} -m 0755 ${BIN} ${DESTDIR}${PREFIX}/bin/attach
	@${INSTALL} -m 0755 bin/attach-picker ${DESTDIR}${PREFIX}/bin/attach-picker
	@echo installing manual page to ${DESTDIR}${MANPREFIX}/man1
	@sed "s/VERSION/${VERSION}/g" < attach.1 > ${DESTDIR}${MANPREFIX}/man1/attach.1
	@chmod 644 ${DESTDIR}${MANPREFIX}/man1/attach.1
	@test -z "${ZSH_COMPLETION}" || { \
		echo installing zsh completion file to ${DESTDIR}${SHAREDIR}/zsh/site-functions; \
		${INSTALL} -Dm644 contrib/attach.zsh ${ZSH_COMPLETION}; }

uninstall:
	@echo removing executable file from ${DESTDIR}${PREFIX}/bin
	@rm -f ${DESTDIR}${PREFIX}/bin/attach ${DESTDIR}${PREFIX}/bin/attach-picker
	@echo removing manual page from ${DESTDIR}${MANPREFIX}/man1
	@rm -f ${DESTDIR}${MANPREFIX}/man1/attach.1
	@echo removing zsh completion file from ${DESTDIR}${SHAREDIR}/zsh/site-functions
	@rm -f ${DESTDIR}${SHAREDIR}/zsh/site-functions/_attach

.PHONY: all static clean debug test dist install installdirs uninstall
