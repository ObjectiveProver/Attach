#!/bin/sh

ATTACH="./bin/attach"

[ ! -z "$1" ] && ATTACH="$1"
[ ! -x "$ATTACH" ] && echo "usage: $0 /path/to/attach" && exit 1

TESTS_OK=0
TESTS_RUN=0

detach() {
	sleep 1
	printf ""
}

# the server clears the screen before replaying the session's recorded output
expected_attach_prolog() {
	printf '\033[H\033[2J'
}

# terminal state reset by the client when it exits, see TERMINAL_RESET in client.c
expected_attach_reset() {
	printf '\033[r\033[<99u\033[=0;1u\033[?1049l\033[<99u\033[=0;1u\033[>4;0m\033[?1l\033>'
	printf '\033[?9l\033[?1000l\033[?1002l\033[?1003l\033[?1005l\033[?1006l\033[?1015l\033[?1016l'
	printf '\033[?1004l\033[?2004l\033[?2026l\033[?2031l\033[?2048l\033[?7h\033[?25h\033[0 q\033[0m'
	printf '\033[999;1H\n'
}

# $1 => session-name, $2 => exit status
expected_attach_epilog() {
	expected_attach_reset
	echo "attach: $1: session terminated with exit status $2"
}

# $1 => session-name, $2 => shell command to run
expected_attach_attached_output() {
	expected_attach_prolog
	sh -c "$2"
	expected_attach_epilog "$1" $?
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

	if $ATTACH "$name" sh -c "$cmd" 2>&1 | sed 's/.$//' > "$output" && sleep 1 &&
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
run_test_detached() {
	check_environment || return 1;

	local name="$1"
	local cmd="$2"
	local output="$name.out"
	local output_expected="$name.expected"

	TESTS_RUN=$((TESTS_RUN + 1))
	echo -n "Running test detached: $name "
	expected_attach_detached_output "$name" "$cmd" > "$output_expected" 2>&1

	# the command starts after the client has detached
	if detach | $ATTACH "$name" sh -c 'sleep 2; exec sh -c "$1"' sh "$cmd" >/dev/null 2>&1 && sleep 2 &&
	   $ATTACH "$name" 2>&1 | sed 's/.$//' > "$output" &&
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
	expected_attach_epilog "$name" $? | tail -1 > "$output_expected" 2>&1

	if detach | $ATTACH "$name" sh -c "$cmd" >/dev/null 2>&1 && sleep 3 &&
	   $ATTACH "$name" 2>&1 | tail -1 | sed 's/.$//' > "$output" &&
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
