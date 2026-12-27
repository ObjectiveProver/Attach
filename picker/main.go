// attach-picker: choose an attach session when a terminal opens.
// Copyright (c) 2026 Jaime Hernandez, ISC license, see LICENSE.
//
//	attach-picker [host ...]
//
// Lists the given hosts that run attach, and their sessions as host:name.
// Enter opens the highlighted entry: a host opens its session named below.
// To open another, type host:name and press Enter: it goes to ssh as is,
// so any ssh destination works, listed or not. A bare host (or host:)
// opens the session named below, :name goes to the first listed host.
// Enter prefers the highlighted entry, Ctrl+O takes what is typed as it is.
// Detaching brings the list back; Esc leaves for a normal shell.
//
// Hosts are ssh destinations, "local" is this machine. Without arguments
// $ATTACH_HOSTS is used, else this machine if attach runs here, else none:
// then the list is empty and waits for a typed one. A host where a
// session is opened is remembered (see hostsFile) and listed after the given
// ones from then on, in every picker. New sessions start in the directory
// set for their host in a config file (see config), if any. Needs key based
// ssh logins for remote hosts. Meant as a terminal's startup command, e.g.
// for Ghostty:
//
//	command = /usr/local/bin/attach-picker
//
// Keep the name attach-picker: it runs `attach` for local sessions.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
)

// session opened when only a host is given
const defaultSession = "main"

// terminal (tab) title while the list is shown; a session's tab is
// titled host:name until a program in it sets its own
const pickerTitle = "attach"

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "-h" || os.Args[1] == "--help") {
		fmt.Println("usage: attach-picker [host ...]")
		fmt.Println("hosts are ssh destinations, \"local\" is this machine; default $ATTACH_HOSTS")
		return
	}

	// terminals may start this without the login shell's PATH
	home, _ := os.UserHomeDir()
	os.Setenv("PATH", "/opt/homebrew/bin:/usr/local/bin:"+home+"/.local/bin:"+os.Getenv("PATH"))
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}

	hosts := os.Args[1:]
	if len(hosts) == 0 {
		hosts = strings.Fields(os.Getenv("ATTACH_HOSTS"))
	}
	if len(hosts) == 0 {
		// without hosts only this machine is listed, if attach runs here
		if _, err := exec.LookPath("attach"); err == nil && !isSelf() {
			hosts = []string{"local"}
		}
	}
	// installed as "attach", listing local sessions would start the
	// picker again and again
	if slices.Contains(hosts, "local") && isSelf() {
		fmt.Fprintln(os.Stderr, "attach-picker: installed as 'attach', it would run itself; rename it to attach-picker")
		loginShell(shell)
	}
	// then the hosts sessions were opened on before, from any tab
	mem := memory{hostsFile()}
	for _, h := range mem.load() {
		if !slices.Contains(hosts, h) && !(h == "local" && isSelf()) {
			hosts = append(hosts, h)
		}
	}

	// Esc, or any failure, leaves for a shell
	m := newModel(hosts, shell, defaultSession)
	m.memory = mem
	m.config.path = configFile()
	if err := run(m); err != nil {
		fmt.Fprintln(os.Stderr, "attach-picker:", err)
	}
	loginShell(shell)
}

// loginShell replaces the picker with a login shell, so the terminal
// stays usable whatever happened. If $SHELL can't be started /bin/sh is, as
// the terminal would close at once, every time it's opened.
func loginShell(shell string) {
	for _, sh := range []string{shell, "/bin/sh"} {
		path, err := exec.LookPath(sh)
		if err == nil {
			err = syscall.Exec(path, []string{sh, "-l"}, os.Environ())
		}
		fmt.Fprintln(os.Stderr, "attach-picker:", err)
	}
	os.Exit(1)
}
