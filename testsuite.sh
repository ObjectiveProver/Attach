#!/bin/sh
#
# Needs a terminal whose input stays open. Without a real one, run it as
#   (sleep 600) | script -qec 'make test' /dev/null
# not with script's input from /dev/null: its end sends a Ctrl-D, which the
# terminal keeps as a NUL byte while no program reads it. The next attach
# client reads that NUL in raw mode and passes it on to the session, whose
# pty echoes it as ^@, and the attached awk test fails.

ATTACH="./bin/attach"

[ ! -z "$1" ] && ATTACH="$1"
[ ! -x "$ATTACH" ] && echo "usage: $0 /path/to/attach" && exit 1

TESTS_OK=0
TESTS_RUN=0

detach() {
	sleep 1
	printf ""
}

# terminal modes reset by the client, see TERMINAL_RESET_MODES in client.c
expected_attach_reset_modes() {
	printf '\0337\033[r\0338\033[<99u\033[=0;1u\033[>4;0m\033[?1l\033>'
	printf '\033[?9l\033[?1000l\033[?1002l\033[?1003l\033[?1005l\033[?1006l\033[?1015l\033[?1016l'
	printf '\033[?1004l\033[?2004l\033[?2026l\033[?2031l\033[?2048l\033[?7h\033[?25h\033[0 q\033[0m'
}

# the client pushes the title and resets the terminal, alternate screen
# included (TERMINAL_SETUP in client.c), then the server clears the screen
# before replaying the session's recorded output
expected_attach_prolog() {
	printf '\033[22;0t\033[?1049h\033[<99u\033[=0;1u\033[?1049l'
	expected_attach_reset_modes
	printf '\033[H\033[2J'
}

# terminal state reset by the client when it exits, see TERMINAL_RESET in client.c
expected_attach_reset() {
	expected_attach_reset_modes
	printf '\033[23;0t\n'
}

# $1 => session-name, $2 => shell command to run
expected_attach_attached_output() {
	expected_attach_prolog
	sh -c "$2"
	expected_attach_reset
}

# $1 => expected exit status, the rest => arguments to attach
# Leaves attach's output in $output with the carriage returns removed.
run_attach() {
	local expected=$1
	shift
	$ATTACH "$@" > "$output.raw" 2>&1
	local status=$?
	sed 's/.$//' "$output.raw" > "$output"
	rm "$output.raw"
	[ $status -eq $expected ] && return 0
	echo "exit status $status, expected $expected"
	return 1
}

# output produced while detached is replayed on attach
# $1 => session-name, $2 => shell command to run
expected_attach_detached_output() {
	expected_attach_attached_output "$1" "$2"
}

check_environment() {
	[ "`$ATTACH | wc -l`" -gt 1 ] && echo Attach session exists && exit 1;
	# only processes of the binary under test, not unrelated sessions
	pgrep -f "^$ATTACH " && echo Attach process exists && exit 1;
	return 0;
}

test_non_existing_command() {
	check_environment || return 1;
	$ATTACH test ./non-existing-command >/dev/null 2>&1
	check_environment || return 1;
}

# $1 => session-name, $2 => shell command to execute
run_test_attached() {
	check_environment || return 1;

	local name="$1"
	local cmd="$2"
	local output="$name.out"
	local output_expected="$name.expected"

	TESTS_RUN=$((TESTS_RUN + 1))
	echo -n "Running test attached: $name "
	expected_attach_attached_output "$name" "$cmd" > "$output_expected" 2>&1
	sh -c "$cmd" >/dev/null 2>&1
	local status=$?

	if run_attach $status "$name" sh -c "$cmd" && sleep 1 &&
	   diff -u "$output_expected" "$output" && check_environment; then
		rm "$output" "$output_expected"
		TESTS_OK=$((TESTS_OK + 1))
		echo "OK"
		return 0
	else
		echo "FAIL"
		return 1
	fi
}

# $1 => session-name, $2 => shell command to execute, $3 => shell command whose
# output is expected, if not the same
run_test_detached() {
	check_environment || return 1;

	local name="$1"
	local cmd="$2"
	local output="$name.out"
	local output_expected="$name.expected"

	TESTS_RUN=$((TESTS_RUN + 1))
	echo -n "Running test detached: $name "
	expected_attach_detached_output "$name" "${3:-$cmd}" > "$output_expected" 2>&1
	sh -c "$cmd" >/dev/null 2>&1
	local status=$?

	# the command starts after the client has detached
	if detach | $ATTACH "$name" sh -c 'sleep 2; exec sh -c "$1"' sh "$cmd" >/dev/null 2>&1 && sleep 2 &&
	   run_attach $status "$name" &&
	   diff -u "$output_expected" "$output" && check_environment; then
		rm "$output" "$output_expected"
		TESTS_OK=$((TESTS_OK + 1))
		echo "OK"
		return 0
	else
		echo "FAIL"
		return 1
	fi
}

# $1 => session-name, $2 => shell command to execute
run_test_attached_detached() {
	check_environment || return 1;

	local name="$1"
	local cmd="$2"
	local output="$name.out"
	local output_expected="$name.expected"

	TESTS_RUN=$((TESTS_RUN + 1))
	echo -n "Running test: $name "
	sh -c "$cmd" >/dev/null 2>&1
	local status=$?
	expected_attach_reset > "$output_expected"

	if detach | $ATTACH "$name" sh -c "$cmd" >/dev/null 2>&1 && sleep 3 &&
	   run_attach $status "$name" && tail -1 "$output" > "$output.last" &&
	   mv "$output.last" "$output" &&
	   diff -u "$output_expected" "$output" && check_environment; then
		rm "$output" "$output_expected"
		TESTS_OK=$((TESTS_OK + 1))
		echo "OK"
		return 0
	else
		echo "FAIL"
		return 1
	fi
}

test_non_existing_command || echo "Execution of non existing command FAILED"

run_test_attached "awk" "awk 'BEGIN {for(i=1;i<=1000;i++) print i}'"
run_test_detached "awk" "awk 'BEGIN {for(i=1;i<=1000;i++) print i}'"

run_test_attached "false" "false"
run_test_detached "false" "false"

run_test_attached "true" "true"
run_test_detached "true" "true"

cat > exit-status.sh <<-EOT
	#!/bin/sh
	exit 42
EOT
chmod +x exit-status.sh

run_test_attached "exit-status" "./exit-status.sh"
run_test_detached "exit-status" "./exit-status.sh"

rm ./exit-status.sh

# a parameter too large for an int must crash neither the client nor, once
# the sequence leaves the 1 MiB replay buffer, the server
run_test_attached "huge-parameter" "printf '\\033[<3294967296u\\033[=1u'; awk 'BEGIN {for(i=1;i<=300000;i++) print i}'"

# $1 => session-name, $2 => shell command, $3 => what its output must contain
# For commands whose output is not known exactly. The command must end.
# timeout stays in the foreground, else the terminal stops the client.
run_test_output() {
	check_environment || return 1;

	TESTS_RUN=$((TESTS_RUN + 1))
	echo -n "Running test output: $1 "
	if timeout --foreground 20 $ATTACH "$1" sh -c "$2" > "$1.out" 2>&1 < /dev/tty && grep -qF "$3" "$1.out"; then
		rm "$1.out"
		TESTS_OK=$((TESTS_OK + 1))
		echo "OK"
		return 0
	else
		echo "FAIL"
		return 1
	fi
}

# attaching to a session from inside itself would loop
run_test_output "self-attach" "$ATTACH self-attach; echo status \$?" "status 1"

# $1 => session-name
# A client which accepts no output, as one whose connection was lost, must
# not keep the session from answering others, nor for long from going on.
run_test_stalled_client() {
	check_environment || return 1;

	local name="$1"
	TESTS_RUN=$((TESTS_RUN + 1))
	echo -n "Running test stalled client: $name "
	sleep 30 | $ATTACH "$name" sh -c "sleep 1; head -c 3000000 /dev/zero; touch $name.done; exit 7" > /dev/null 2>&1 &
	local client=$!
	sleep 0.5
	kill -STOP $client
	sleep 2
	timeout 3 $ATTACH > "$name.out" && grep -q "$name" "$name.out"
	local listed=$?
	local i=0
	while [ $i -lt 15 ] && [ ! -e "$name.done" ]; do sleep 1; i=$((i + 1)); done
	kill -KILL $client
	timeout --foreground 5 $ATTACH "$name" > /dev/null 2>&1 < /dev/tty
	if [ $? -eq 7 ] && [ $listed -eq 0 ] && [ -e "$name.done" ]; then
		rm "$name.out" "$name.done"
		TESTS_OK=$((TESTS_OK + 1))
		echo "OK"
		return 0
	else
		echo "FAIL"
		return 1
	fi
}

run_test_stalled_client "stalled-client"

# $1 => session-name
# A program which does not read what is pasted must not keep the session from
# answering others, and gets all of it once it reads.
run_test_large_paste() {
	check_environment || return 1;

	local name="$1"
	TESTS_RUN=$((TESTS_RUN + 1))
	echo -n "Running test large paste: $name "
	{ sleep 1; head -c 600000 /dev/zero | tr '\0' x; } |
		$ATTACH "$name" sh -c "stty raw -echo; sleep 4; head -c 600000 | wc -c > $name.count" > /dev/null 2>&1 &
	sleep 2
	timeout 2 $ATTACH > "$name.out" && grep -q "$name" "$name.out"
	local listed=$?
	timeout --foreground 10 $ATTACH "$name" > /dev/null 2>&1 < /dev/tty
	if [ $? -eq 0 ] && [ $listed -eq 0 ] && [ "$(cat "$name.count")" -eq 600000 ]; then
		rm "$name.out" "$name.count"
		TESTS_OK=$((TESTS_OK + 1))
		echo "OK"
		return 0
	else
		echo "FAIL"
		return 1
	fi
}

run_test_large_paste "large-paste"

# $1 => session-name, $2 => shell command, $3 => expected exit status
run_test_status() {
	check_environment || return 1;

	TESTS_RUN=$((TESTS_RUN + 1))
	echo -n "Running test status: $1 "
	timeout --foreground 5 $ATTACH "$1" sh -c "$2" > /dev/null 2>&1 < /dev/tty
	local status=$?
	if [ $status -eq $3 ]; then
		TESTS_OK=$((TESTS_OK + 1))
		echo "OK"
		return 0
	else
		echo "exit status $status, expected $3 FAIL"
		return 1
	fi
}

# a command killed by a signal does not look like a success
run_test_status "killed" 'kill -KILL $$' 137

# the session ends with its command, also when something in the background
# keeps the terminal open, silent or writing without end
run_test_output "background" "setsid sleep 40 & sleep 0.3; echo last words" "last words"
run_test_output "background-output" "(trap '' HUP; exec timeout 40 yes) & sleep 0.3; exit 0" "y"

# $1 => session-name
# The end of a paste arrives in two parts, the detach key after it works.
run_test_split_paste() {
	check_environment || return 1;

	local name="$1"
	TESTS_RUN=$((TESTS_RUN + 1))
	echo -n "Running test split paste: $name "
	{ sleep 1; printf '\033[200~a\034b\033[20'; sleep 0.3; printf '1~'; sleep 0.3; printf '\034after'; sleep 1; } |
		$ATTACH "$name" sh -c "stty raw -echo; timeout --foreground 3 cat > $name.out; true" > /dev/null 2>&1
	timeout --foreground 5 $ATTACH "$name" > /dev/null 2>&1 < /dev/tty
	printf '\033[200~a\034b\033[201~' > "$name.expected"
	if cmp "$name.expected" "$name.out"; then
		rm "$name.expected" "$name.out"
		TESTS_OK=$((TESTS_OK + 1))
		echo "OK"
		return 0
	else
		echo "FAIL"
		return 1
	fi
}

run_test_split_paste "split-paste"

# queries, the bell, notifications and the clipboard are left out of the replay,
# short or long; other strings (here a title) and the bell which ends them are not
cat > events.sh <<-'EOT'
	#!/bin/sh
	long() { head -c 2000 /dev/zero | tr '\0' A; }
	[ "$1" = all ] && all() { printf "$1"; } || all() { :; }
	printf 'a'; all '\a'; printf 'b'; all '\033]52;c;QQ==\a'
	printf 'c'; all '\033]9;note\033\\'; printf 'd\033]2;t\a'
	printf 'e'; all '\033]777;notify;x\a'; printf 'f\n'
	[ "$1" = all ] && { printf '\033]52;c;'; long; printf '\a'; }
	[ "$1" = all ] && { printf '\033]4'; for i in $(seq 0 255); do printf ";$i;?"; done; printf '\a\033[\a6n'; }
	printf 'g\033]2;'; long; printf '\ah\n'
EOT
chmod +x events.sh

run_test_detached "events" "./events.sh all" "./events.sh"

rm ./events.sh

# the session used last is listed first, however often they are listed
run_test_order() {
	check_environment || return 1;

	TESTS_RUN=$((TESTS_RUN + 1))
	echo -n "Running test order "
	local name order=
	for name in one two three; do
		sleep 0.3 | $ATTACH $name sleep 20 > /dev/null 2>&1
	done
	sleep 0.3 | $ATTACH one > /dev/null 2>&1
	for i in 1 2 3; do
		order="$order$($ATTACH | sed '1d; s/.*\t//' | tr '\n' ' ')"
	done
	kill $($ATTACH | sed 1d | cut -f 3)
	sleep 0.5
	if [ "$order" = "one three two one three two one three two " ]; then
		TESTS_OK=$((TESTS_OK + 1))
		echo "OK"
		return 0
	else
		echo "$order FAIL"
		return 1
	fi
}

run_test_order

# $1 => session-name, $2 => signal, $3 => expected exit status, $4 => what the
# client says, if anything
# A client which gets a signal leaves the terminal as it was, and the session
# running.
run_test_signal() {
	check_environment || return 1;

	local name="$1"
	TESTS_RUN=$((TESTS_RUN + 1))
	echo -n "Running test signal: $name "
	local before=$(stty -g < /dev/tty)
	(sleep 1; pkill -$2 -o -f "^$ATTACH $name ") &
	$ATTACH "$name" sleep 4 > "$name.out" 2>&1 < /dev/tty
	local status=$?
	local after=$(stty -g < /dev/tty)
	timeout --foreground 8 $ATTACH "$name" > /dev/null 2>&1 < /dev/tty
	# the title is restored last
	if [ $? -eq 0 ] && [ $status -eq $3 ] && [ "$before" = "$after" ] &&
	   grep -qF "$(printf '\033[23;0t')" "$name.out" && grep -q "$4" "$name.out"; then
		rm "$name.out"
		TESTS_OK=$((TESTS_OK + 1))
		echo "OK"
		return 0
	else
		echo "exit status $status, expected $3 FAIL"
		return 1
	fi
}

run_test_signal "sigterm" TERM 0 detached
# what the checks built in raise when they find a bug
run_test_signal "crash" ILL 132 ""

# names which contain the host's, and a relative folder of sockets
run_test_listed() {
	check_environment || return 1;

	TESTS_RUN=$((TESTS_RUN + 1))
	echo -n "Running test listed "
	local name="a@$(uname -n)" listed relative
	sleep 0.3 | $ATTACH "$name" sleep 20 > /dev/null 2>&1
	listed=$($ATTACH | sed '1d; s/.*\t//')
	kill $($ATTACH | sed 1d | cut -f 3)
	mkdir -p rel
	sleep 0.3 | ATTACH_SOCKET_DIR=rel $ATTACH b sleep 20 > /dev/null 2>&1
	relative=$(ATTACH_SOCKET_DIR=rel $ATTACH | sed '1d; s/.*\t//')
	kill $(ATTACH_SOCKET_DIR=rel $ATTACH | sed 1d | cut -f 3)
	sleep 0.5
	rm -r rel
	if [ "$listed" = "$name" ] && [ "$relative" = b ]; then
		TESTS_OK=$((TESTS_OK + 1))
		echo "OK"
		return 0
	else
		echo "'$listed' '$relative' FAIL"
		return 1
	fi
}

run_test_listed

# a server which does not answer is listed as such, and does not hold up the
# others, not even when no more connections to it are possible
run_test_stuck() {
	check_environment || return 1;

	TESTS_RUN=$((TESTS_RUN + 1))
	echo -n "Running test stuck "
	local server start took listed i
	sleep 0.3 | $ATTACH stuck sleep 20 > /dev/null 2>&1
	server=$($ATTACH | sed 1d | cut -f 3)
	sleep 0.3 | $ATTACH other sleep 20 > /dev/null 2>&1
	kill -STOP $server
	start=$(date +%s)
	for i in 1 2 3 4 5 6 7 8; do
		$ATTACH > /dev/null &
	done
	wait
	listed=$($ATTACH | sed '1d; s/^\(.\).*\t\([-0-9]\)[0-9]*\t/\1\2/; s/ [0-9]/ n/' | tr '\n' ' ')
	$ATTACH stuck true > /dev/null 2> stuck.err < /dev/null
	took=$(($(date +%s) - start))
	kill -CONT $server
	sleep 0.5
	kill $($ATTACH | sed 1d | cut -f 3)
	sleep 0.5
	if [ "$listed" = " nother ?-stuck " ] && [ $took -le 12 ] && grep -q "timed out" stuck.err &&
	   [ -z "$($ATTACH | sed 1d)" ]; then
		rm stuck.err
		TESTS_OK=$((TESTS_OK + 1))
		echo "OK"
		return 0
	else
		echo "'$listed' after $took s, $(cat stuck.err) FAIL"
		return 1
	fi
}

run_test_stuck

# SIGUSR1 to the server recreates a deleted socket, with the session's state
run_test_sigusr1() {
	check_environment || return 1;

	TESTS_RUN=$((TESTS_RUN + 1))
	echo -n "Running test sigusr1 "
	sleep 3 | $ATTACH usr1 sh -c 'echo "$ATTACH_SOCKET" > usr1.socket; sleep 20' > /dev/null 2>&1 &
	sleep 1
	local server=$($ATTACH | sed 1d | cut -f 3)
	rm "$(cat usr1.socket)"
	kill -USR1 $server
	sleep 0.5
	local listed=$($ATTACH | sed 1d | cut -c 1)
	kill $server
	wait $!
	rm usr1.socket
	if [ "$listed" = "*" ]; then
		TESTS_OK=$((TESTS_OK + 1))
		echo "OK"
		return 0
	else
		echo "'$listed' FAIL"
		return 1
	fi
}

run_test_sigusr1

cat > long-running.sh <<-EOT
	#!/bin/sh
	echo Start
	date
	sleep 3
	echo Hello World
	sleep 3
	echo End
	date
	exit 1
EOT
chmod +x long-running.sh

run_test_attached_detached "attach-detach" "./long-running.sh"

rm ./long-running.sh

[ $TESTS_OK -eq $TESTS_RUN ]
