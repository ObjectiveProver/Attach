VERSION = 0.1

CFLAGS_STD ?= -std=c99 -D_POSIX_C_SOURCE=200809L -D_XOPEN_SOURCE=700 -DNDEBUG
CFLAGS_STD += -DVERSION=\"${VERSION}\"

LDFLAGS_STD ?= -lc -lutil

STRIP ?= strip
INSTALL ?= install

# attach runs only on Linux: on macOS, where only the terminal runs, the
# install is just the picker, for the user in ~/.local/bin (under sudo,
# still the home of whoever ran sudo, which checkdest then refuses)
OS := $(shell uname -s)
ifeq (${OS},Darwin)
PREFIX ?= $(shell eval echo ~$$SUDO_USER)/.local
INSTALL_ATTACH =
else
PREFIX ?= /usr/local
INSTALL_ATTACH = yes
endif
SHAREDIR ?= ${PREFIX}/share
MANPREFIX ?= ${SHAREDIR}/man

# the zsh completion is installed only when zsh is the login shell, under
# sudo that of the user who ran sudo (getent on Linux, dscl on macOS, as
# sudo sets SHELL to root's); packagers can pass LOGIN_SHELL=zsh
LOGIN_SHELL := $(shell s=; test -n "$$SUDO_USER" && \
	s=$$( (getent passwd "$$SUDO_USER" || \
		dscl . -read "/Users/$$SUDO_USER" UserShell) 2>/dev/null | \
		sed 's/.*[:[:space:]]//'); echo "$${s:-$$SHELL}")
ZSH_COMPLETION = $(if ${INSTALL_ATTACH},$(if $(filter zsh,$(notdir ${LOGIN_SHELL})),${DESTDIR}${SHAREDIR}/zsh/site-functions/_attach))
# what install puts in place besides the picker
ATTACH_FILES = $(if ${INSTALL_ATTACH},${DESTDIR}${PREFIX}/bin/attach \
	${DESTDIR}${MANPREFIX}/man1/attach.1 ${ZSH_COMPLETION})

SRC = attach.c
# the release binary, kept in the repository so it can be installed by copying
BIN = bin/attach

# the session picker, in Go, cross-built for the machines terminals run on
# and kept in the repository like bin/attach; needs Go only to build it
GO ?= go
PICKER_PLATFORMS = darwin-arm64 linux-amd64
PICKER_BINS = $(foreach p,${PICKER_PLATFORMS},bin/$p/attach-picker)
PICKER_SRC = $(wildcard picker/*.go) picker/go.mod
# the picker for the machine make runs on, e.g. linux-amd64; under Rosetta
# uname -m says x86_64 on Apple Silicon, so macOS is asked for the hardware
PICKER_HERE := $(shell os=$$(uname -s | tr A-Z a-z); arch=$$(uname -m); \
	test "$$os" = darwin && \
		test "$$(sysctl -n hw.optional.arm64 2>/dev/null)" = 1 && arch=arm64; \
	echo "$$os-$$arch" | sed 's/x86_64$$/amd64/; s/aarch64$$/arm64/')

all: ${BIN}

# Self-contained binary which runs on any x86-64 Linux, needs musl-gcc
# (Debian/Ubuntu: musl-tools). glibc is not used because its static
# getpwuid still loads shared NSS modules at runtime.
CC_STATIC ?= musl-gcc
# hardening: stack protector, position independent (static-pie, the load
# address is randomized) and read-only relocations. A number that overflows or
# an index outside of its array stops the program there (SIGILL), instead of
# it going on with corrupted memory. _FORTIFY_SOURCE would do nothing, musl
# does not support it.
CFLAGS_STATIC ?= -Os -pipe -ffunction-sections -fdata-sections -fPIE -fstack-protector-all \
	-fstack-clash-protection -fsanitize=signed-integer-overflow,bounds \
	-fsanitize-undefined-trap-on-error
LDFLAGS_STATIC ?= -static-pie -Wl,--gc-sections -Wl,-z,now -Wl,-z,relro

${BIN}: *.c
	@mkdir -p bin
	${CC_STATIC} ${CFLAGS_STATIC} ${CFLAGS_STD} ${SRC} \
		${LDFLAGS_STATIC} ${LDFLAGS_STD} -o $@
	${STRIP} $@

static: ${BIN}

picker: ${PICKER_BINS}

# everything kept in bin; all leaves out the picker, so it doesn't need Go
build: ${BIN} ${PICKER_BINS}

# static (no cgo), without build paths, debug info or the commit, so that the
# same sources always give the same binary
bin/%/attach-picker: ${PICKER_SRC}
	@mkdir -p $(@D)
	CGO_ENABLED=0 GOOS=$(word 1,$(subst -, ,$*)) GOARCH=$(word 2,$(subst -, ,$*)) \
		${GO} -C picker build -trimpath -buildvcs=false -ldflags "-s -w" -o $(CURDIR)/$@ .

# the sources have none of these warnings, see check; signal handlers and
# callbacks have parameters they don't use
CFLAGS_WARN = -Wall -Wextra -pedantic -Wno-unused-parameter -Wconversion \
	-Wsign-conversion -Wshadow -Wstrict-prototypes -Wmissing-prototypes \
	-Wold-style-definition -Wpointer-arith -Wcast-qual -Wwrite-strings \
	-Wundef -Wvla -Wformat=2 -Wdouble-promotion

# ./attach with debug output on stderr, for development
CFLAGS_DEBUG ?= -UNDEBUG -O0 -g ${CFLAGS_WARN}

debug: *.c
	${CC_STATIC} ${CFLAGS_STD} ${CFLAGS_DEBUG} ${SRC} -static ${LDFLAGS_STD} -o attach

# needs a terminal whose input stays open (see testsuite.sh), sessions are
# kept apart from the real ones; the picker's tests need Go
# Both runs of the suite have a HOME of their own as well: attach goes to the
# folder there if it can't use the other, and never to that with real sessions.
test: ${BIN} test-picker test-corpus test-faults
	@dir=$$(mktemp -d) && HOME=$$dir ATTACH_SOCKET_DIR=$$dir ./testsuite.sh ./${BIN}; \
		status=$$?; rm -rf "$$dir"; exit $$status

test-picker:
	${GO} -C picker test ./...

# Fuzzing of the parsers, see fuzz/fuzz.c: each target runs for FUZZ_TIME
# seconds, all at once with FUZZ_WORKERS processes each. Needs clang. Inputs
# that break something are left in fuzz/out as crash-*. Function names are not
# looked up online, which can stop a fuzzer for its whole time.
FUZZ_TARGETS = scanner replay input packets
FUZZ_TIME ?= 60
FUZZ_WORKERS ?= 2
CLANG ?= clang
CFLAGS_FUZZ = -g -O1 -fsanitize=address,undefined -fno-sanitize-recover=undefined

fuzz/out/%: fuzz/fuzz.c *.c
	@mkdir -p $(@D)
	${CLANG} ${CFLAGS_STD} ${CFLAGS_FUZZ} -fsanitize=fuzzer -DTARGET=fuzz_$* $< -o $@ -lutil

fuzz: $(addprefix fuzz/out/,${FUZZ_TARGETS})
	@rm -f fuzz/out/crash-*
	@echo "fuzzing for ${FUZZ_TIME} seconds"
	@export DEBUGINFOD_URLS=; for t in ${FUZZ_TARGETS}; do \
		mkdir -p fuzz/out/found-$$t; \
		for w in $$(seq ${FUZZ_WORKERS}); do \
			fuzz/out/$$t -max_total_time=${FUZZ_TIME} -max_len=4096 -timeout=5 \
				-rss_limit_mb=1024 -dict=fuzz/dict -print_final_stats=1 \
				-artifact_prefix=fuzz/out/crash-$$t- \
				fuzz/out/found-$$t fuzz/corpus/$$t > fuzz/out/$$t-$$w.log 2>&1 || \
				echo "$$t failed, see fuzz/out/$$t-$$w.log" > fuzz/out/crash-$$t-$$w.txt & \
		done; \
	done; wait
	@for t in ${FUZZ_TARGETS}; do \
		echo "$$t: $$(cat fuzz/out/$$t-*.log | awk '/number_of_executed_units/ {n += $$2} END {print n+0}') runs"; done
	@! cat fuzz/out/crash-*.txt 2>/dev/null

# Everything that finds mistakes without looking for a certain one: warnings of
# the compilers, their analyzers, and the test suite on a build which stops at
# memory errors and undefined behaviour. Needs gcc, clang and, as test, a
# terminal whose input stays open.
check: check-warnings check-analyzers check-sanitizers

CHECK_SRC = ${SRC} fuzz/fuzz.c fuzz/faults.c

check-warnings:
	@for f in ${CHECK_SRC}; do for n in -DNDEBUG -UNDEBUG; do \
		for c in "gcc -O2" "${CC_STATIC} -O2" "${CLANG}"; do \
			echo "$$c $$n $$f"; \
			$$c ${CFLAGS_STD} $$n ${CFLAGS_WARN} -Werror -c $$f -o /dev/null || exit 1; \
		done; done; done

# clang's analyzer only warns, whatever it finds
check-analyzers:
	gcc ${CFLAGS_STD} -O2 -fanalyzer -Werror -c ${SRC} -o /dev/null
	@echo "${CLANG} --analyze ${SRC}"
	@out=$$(${CLANG} ${CFLAGS_STD} --analyze -Xclang -analyzer-output=text ${SRC} 2>&1); \
		test -z "$$out" || { echo "$$out"; exit 1; }

# The name of the program decides that of the folder of its sessions. A server
# has no terminal to report to, so reports go to files; those of earlier runs
# are older than the file start.
SANITIZED = fuzz/out/san

${SANITIZED}/bin/attach: *.c
	@mkdir -p $(@D)
	${CC} ${CFLAGS_STD} ${CFLAGS_FUZZ} ${SRC} -o $@ -lutil

check-sanitizers: ${SANITIZED}/bin/attach
	@touch ${SANITIZED}/start
	@log=log_path=$(CURDIR)/${SANITIZED}/report; \
		HOME=$(CURDIR)/${SANITIZED} ATTACH_SOCKET_DIR=$(CURDIR)/${SANITIZED} ASAN_OPTIONS=$$log UBSAN_OPTIONS=$$log \
			./testsuite.sh ${SANITIZED}/bin/attach
	@reports=$$(find ${SANITIZED} -name 'report.*' -newer ${SANITIZED}/start); \
		test -z "$$reports" || { cat $$reports; exit 1; }

# adds what fuzzing found that reaches new code to the inputs kept
fuzz-corpus: $(addprefix fuzz/out/,${FUZZ_TARGETS})
	@for t in ${FUZZ_TARGETS}; do mkdir -p fuzz/out/found-$$t fuzz/corpus/$$t; \
		DEBUGINFOD_URLS= fuzz/out/$$t -merge=1 -use_counters=0 -max_len=4096 fuzz/corpus/$$t fuzz/out/found-$$t 2>&1 | tail -n 1; done

# runs the inputs kept once, without clang
test-corpus: fuzz/fuzz.c *.c
	@mkdir -p fuzz/out
	@${CC} ${CFLAGS_STD} ${CFLAGS_FUZZ} fuzz/fuzz.c -o fuzz/out/corpus -lutil
	@fuzz/out/corpus fuzz/corpus

# sessions in which calls fail and signals arrive at bad moments
test-faults: fuzz/faults.c *.c
	@mkdir -p fuzz/out
	@${CC} ${CFLAGS_STD} ${CFLAGS_FUZZ} fuzz/faults.c -o fuzz/out/faults -lutil
	@fuzz/out/faults

clean:
	@echo cleaning
	@rm -f attach attach-*.tar.gz
	@rm -rf fuzz/out

dist: clean
	@echo creating dist tarball
	@git archive --prefix=attach-${VERSION}/ -o attach-${VERSION}.tar.gz HEAD

# under sudo, refuses a destination in the home folder of the user who ran
# sudo, as the files and folders made there would belong to root and a
# later install without sudo could not replace them; and refuses a ~ left
# unexpanded (zsh leaves the one in PREFIX=~/.local), which sudo's shell
# would take as root's home on Linux and maybe as the user's on macOS
checkdest:
	@test -n "$$SUDO_USER" && test "$$(id -u)" = 0 || exit 0; \
	home=$$(eval echo "~$$SUDO_USER"); \
	for d in "${DESTDIR}${PREFIX}" "${DESTDIR}${MANPREFIX}" "${DESTDIR}${SHAREDIR}"; do \
		case "$$d" in \
		*~*) echo "$$d: give the folder without ~, e.g. PREFIX=\$$HOME/.local"; exit 1;; \
		"$$home"|"$$home"/*) echo "$$d is in $$home: install there without sudo"; exit 1;; \
		esac; \
	done

installdirs: checkdest
	@${INSTALL} -d ${DESTDIR}${PREFIX}/bin \
		$(if ${INSTALL_ATTACH},${DESTDIR}${MANPREFIX}/man1)

# copies the already built binaries, it never builds: on Linux attach, its
# manual page, the picker for this machine if there is one, and the zsh
# completion when zsh is the login shell; on macOS only the picker. Asks
# once before replacing installed files, without a terminal (scripts,
# packaging) they are replaced. Then warns when another copy that comes
# first in PATH would run instead (not under sudo, whose PATH is not the user's)
install: installdirs
	@if test -n "${INSTALL_ATTACH}"; then \
		test -x ${BIN} || { echo "${BIN} is missing, run make first"; exit 1; }; \
	else \
		test -x bin/${PICKER_HERE}/attach-picker || \
			{ echo "no attach-picker for ${PICKER_HERE}, nothing installed"; exit 1; }; \
	fi
	@existing=; \
	for f in ${ATTACH_FILES} ${DESTDIR}${PREFIX}/bin/attach-picker; do \
		case "$$f" in */attach-picker) \
			test -x bin/${PICKER_HERE}/attach-picker || continue;; esac; \
		test -e "$$f" && existing="$$existing $$f"; \
	done; \
	if test -n "$$existing" && test -t 0; then \
		echo "already installed:$$existing"; \
		printf 'replace them? [Y/n] '; \
		read answer; \
		case "$$answer" in [nN]*) echo "nothing installed"; exit 1;; esac; \
	fi
	@test -z "${INSTALL_ATTACH}" || { \
		echo installing attach to ${DESTDIR}${PREFIX}/bin; \
		${INSTALL} -m 0755 ${BIN} ${DESTDIR}${PREFIX}/bin/attach; }
	@if test -x bin/${PICKER_HERE}/attach-picker; then \
		echo installing attach-picker to ${DESTDIR}${PREFIX}/bin; \
		${INSTALL} -m 0755 bin/${PICKER_HERE}/attach-picker ${DESTDIR}${PREFIX}/bin/attach-picker; \
	else \
		echo "no attach-picker for ${PICKER_HERE}, not installed"; \
	fi
	@test -z "${INSTALL_ATTACH}" || { \
		echo installing manual page to ${DESTDIR}${MANPREFIX}/man1; \
		sed "s/VERSION/${VERSION}/g" < attach.1 > ${DESTDIR}${MANPREFIX}/man1/attach.1 && \
		chmod 644 ${DESTDIR}${MANPREFIX}/man1/attach.1; }
	@test -z "${ZSH_COMPLETION}" || { \
		echo installing zsh completion file to ${DESTDIR}${SHAREDIR}/zsh/site-functions; \
		${INSTALL} -Dm644 contrib/attach.zsh ${ZSH_COMPLETION}; }
	@test -z "${DESTDIR}" && test "$$(id -u)" != 0 || exit 0; \
	for c in $(if ${INSTALL_ATTACH},attach) attach-picker; do \
		f=${PREFIX}/bin/$$c; test -e "$$f" || continue; \
		p=$$(command -v $$c) || { echo "note: ${PREFIX}/bin is not in PATH"; continue; }; \
		test "$$p" -ef "$$f" || echo "warning: $$p comes first in PATH, it runs instead of $$f"; \
	done

uninstall:
	@echo removing executable file from ${DESTDIR}${PREFIX}/bin
	@rm -f ${DESTDIR}${PREFIX}/bin/attach ${DESTDIR}${PREFIX}/bin/attach-picker
	@echo removing manual page from ${DESTDIR}${MANPREFIX}/man1
	@rm -f ${DESTDIR}${MANPREFIX}/man1/attach.1
	@echo removing zsh completion file from ${DESTDIR}${SHAREDIR}/zsh/site-functions
	@rm -f ${DESTDIR}${SHAREDIR}/zsh/site-functions/_attach

.PHONY: all static build picker clean debug test test-picker test-corpus test-faults check check-warnings check-analyzers check-sanitizers fuzz fuzz-corpus dist checkdest install installdirs uninstall
