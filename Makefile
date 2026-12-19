VERSION = 0.1

CFLAGS_STD ?= -std=c99 -D_POSIX_C_SOURCE=200809L -D_XOPEN_SOURCE=700 -DNDEBUG
CFLAGS_STD += -DVERSION=\"${VERSION}\"

LDFLAGS_STD ?= -lc -lutil

STRIP ?= strip
INSTALL ?= install

PREFIX ?= /usr/local
SHAREDIR ?= ${PREFIX}/share
MANPREFIX ?= ${SHAREDIR}/man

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

# needs a terminal, sessions are kept apart from the real ones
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

# copies the already built binary, it never builds
install: installdirs
	@test -x ${BIN} || { echo "${BIN} is missing, run make first"; exit 1; }
	@echo installing attach and attach-picker to ${DESTDIR}${PREFIX}/bin
	@${INSTALL} -m 0755 ${BIN} ${DESTDIR}${PREFIX}/bin/attach
	@${INSTALL} -m 0755 bin/attach-picker ${DESTDIR}${PREFIX}/bin/attach-picker
	@echo installing manual page to ${DESTDIR}${MANPREFIX}/man1
	@sed "s/VERSION/${VERSION}/g" < attach.1 > ${DESTDIR}${MANPREFIX}/man1/attach.1
	@chmod 644 ${DESTDIR}${MANPREFIX}/man1/attach.1

install-completion:
	@echo installing zsh completion file to ${DESTDIR}${SHAREDIR}/zsh/site-functions
	@${INSTALL} -Dm644 contrib/attach.zsh ${DESTDIR}${SHAREDIR}/zsh/site-functions/_attach

uninstall:
	@echo removing executable file from ${DESTDIR}${PREFIX}/bin
	@rm -f ${DESTDIR}${PREFIX}/bin/attach ${DESTDIR}${PREFIX}/bin/attach-picker
	@echo removing manual page from ${DESTDIR}${MANPREFIX}/man1
	@rm -f ${DESTDIR}${MANPREFIX}/man1/attach.1
	@echo removing zsh completion file from ${DESTDIR}${SHAREDIR}/zsh/site-functions
	@rm -f ${DESTDIR}${SHAREDIR}/zsh/site-functions/_attach

.PHONY: all static clean debug test dist install installdirs install-completion uninstall
