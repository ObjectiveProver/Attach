// attach-picker: choose an attach session when a terminal opens.
// Copyright (c) 2026 Jaime Hernandez, ISC license, see LICENSE.
//
//	attach-picker [host ...]
//	attach-picker --check-config
//
// Lists the given hosts that run attach, and their sessions as host:name.
// Enter opens the highlighted entry: a host opens its session named below.
// To open another, type host:name and press Enter: it goes to ssh as is,
// so any ssh destination works, listed or not. A bare host (or host:)
// opens the session named below, :name goes to the first listed host.
// Enter prefers the highlighted entry, Ctrl+o takes what is typed as it is.
// Detaching brings the list back; Esc leaves for a normal shell.
//
// Hosts are ssh destinations, "local" is this machine. The ones listed are
// the arguments, else those in the config file (see config), which also has
// the directories new sessions start in. --check-config checks that file, and
// offers to create or update it.
//
// Without that file $ATTACH_HOSTS is used, else this machine if attach runs
// here, else none: then the list is empty and waits for a typed one. A host
// where a session is opened is then remembered (see hostsFile) and listed
// after the given ones from then on, in every picker.
//
// Needs key based ssh logins for remote hosts. Meant as a terminal's startup
// command, e.g. for Ghostty:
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
		fmt.Println("       attach-picker " + checkOption)
		fmt.Println("hosts are ssh destinations, \"local\" is this machine; default: those in")
		fmt.Println(configFile() + ", else $ATTACH_HOSTS and those used before")
		fmt.Println(checkOption + " checks that file, and offers to create or update it")
		return
	}

	// terminals may start this without the login shell's PATH
	home, _ := os.UserHomeDir()
	os.Setenv("PATH", "/opt/homebrew/bin:/usr/local/bin:"+home+"/.local/bin:"+os.Getenv("PATH"))
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}

	conf, mem := config{path: configFile()}, memory{hostsFile()}
	hosts := os.Args[1:]
	given := len(hosts) > 0
	if given && hosts[0] == checkOption {
		confirm := askYesNo
		if !isTerminal(os.Stdin) || !isTerminal(os.Stdout) {
			confirm = nil
		}
		os.Exit(checkConfig(conf.path, hostsWithoutConfig(nil, mem), os.Stdout, confirm))
	}

	// what is wrong with the file is shown with the list, which reads it
	// again
	conf.load()
	if !conf.listsHosts() {
		hosts = hostsWithoutConfig(hosts, mem)
	}
	// installed as "attach", listing local sessions would start the
	// picker again and again
	if slices.Contains(hosts, "local") && isSelf() {
		fmt.Fprintln(os.Stderr, "attach-picker: installed as 'attach', it would run itself; rename it to attach-picker")
		loginShell(shell)
	}

	// Esc, or any failure, leaves for a shell
	m := newModel(hosts, shell, defaultSession)
	m.memory, m.config, m.given = mem, conf, given
	if err := run(m); err != nil {
		fmt.Fprintln(os.Stderr, "attach-picker:", err)
	}
	loginShell(shell)
}

// hostsWithoutConfig returns the hosts to list when no config file does.
func hostsWithoutConfig(given []string, mem memory) []string {
	hosts := given
	if len(hosts) == 0 {
		hosts = strings.Fields(os.Getenv("ATTACH_HOSTS"))
	}
	if len(hosts) == 0 {
		// without hosts only this machine is listed, if attach runs here
		if _, err := exec.LookPath("attach"); err == nil && !isSelf() {
			hosts = []string{"local"}
		}
	}
	// then the hosts sessions were opened on before, from any tab
	for _, h := range mem.load() {
		if !slices.Contains(hosts, h) && !(h == "local" && isSelf()) {
			hosts = append(hosts, h)
		}
	}
	return hosts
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
