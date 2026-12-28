package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
	"unicode"
)

// session is one line of attach's session list.
type session struct {
	Name     string
	Attached bool   // a client is attached ("*")
	Exited   bool   // its command has ended ("+")
	Stuck    bool   // its server doesn't answer ("?")
	Started  string // creation time on its host, "2026-12-19 18:01:32"
}

// command returns a command that ends with ctx. Its output is then waited
// for only shortly: ssh may leave a process behind that keeps it open, such
// as the connection to a jump host or a shared one (ControlPersist).
func command(ctx context.Context, name string, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, name, args...)
	c.WaitDelay = 500 * time.Millisecond
	return c
}

// listCommand returns the command that lists host's sessions.
func listCommand(ctx context.Context, host string) *exec.Cmd {
	if host == "local" {
		return command(ctx, "attach")
	}
	return command(ctx, "ssh", "-n", "-o", "ConnectTimeout=3",
		"-o", "BatchMode=yes", "--", host, "attach")
}

// listHost asks host for its sessions. An error means it can't be
// reached, or doesn't run attach.
func listHost(host string) ([]session, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := listCommand(ctx, host).Output()
	// the list counts even if attach failed after printing it
	if sessions, perr := parseList(string(out)); perr == nil {
		return sessions, nil
	}
	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return nil, errors.New("timed out")
	case errors.As(err, &ee) && host != "local" && ee.ExitCode() == 255:
		return nil, errors.New("ssh failed")
	}
	return nil, errors.New("no attach")
}

// parseList reads attach's session list: a header line, then for each
// session its status, start time, pid and name, separated by tabs, e.g.
// "* Sat\t 2026-12-19 18:01:32\t25283\tmain". Lines before the header come
// from the shell's startup files there. Without the header attach didn't run.
func parseList(out string) ([]session, error) {
	sc := bufio.NewScanner(strings.NewReader(out))
	found := false
	for !found && sc.Scan() {
		found = strings.HasPrefix(sc.Text(), "Active sessions (on host ")
	}
	if !found {
		return nil, errors.New("no session list")
	}
	var list []session
	for sc.Scan() {
		f := strings.Split(sc.Text(), "\t")
		if len(f) < 4 {
			continue
		}
		s := session{Name: f[len(f)-1], Started: strings.TrimSpace(f[len(f)-3])}
		switch {
		case strings.HasPrefix(f[0], "*"):
			s.Attached = true
		case strings.HasPrefix(f[0], "+"):
			s.Exited = true
		case strings.HasPrefix(f[0], "?"):
			s.Stuck = true
		}
		// control characters would reach the terminal
		if s.Name != "" && !strings.ContainsFunc(s.Name, unicode.IsControl) {
			list = append(list, s)
		}
	}
	return list, nil
}

// hostCheck tells whether a query typed without ":" names a host.
type hostCheck struct {
	hosts []string
	// sshHostname returns the hostname ssh would connect to for dest,
	// "" if ssh -G fails
	sshHostname func(dest string) string
	// resolves tells whether a name resolves to an address
	resolves func(name string) bool
}

func newHostCheck(hosts []string) hostCheck {
	return hostCheck{hosts, sshHostname, resolves}
}

// isHost: a listed host, an alias from the ssh config whose HostName
// differs from the one any other name gets (ssh -G only reads the
// config, it doesn't connect), or a name that resolves.
func (c hostCheck) isHost(q string) bool {
	for _, h := range c.hosts {
		if q == h {
			return true
		}
	}
	if q == "" || strings.HasPrefix(q, "-") || !validHost.MatchString(q) || strings.Contains(q, ":") {
		return false
	}
	got := strings.ToLower(c.sshHostname(q))
	if got == "" {
		return false
	}
	const none = "attach-picker-none"
	other := strings.ToLower(strings.Replace(c.sshHostname(none), none, q, 1))
	if got != other && got != strings.ToLower(q) {
		return true
	}
	return c.resolves(got)
}

func sshHostname(dest string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := command(ctx, "ssh", "-G", "--", dest).Output()
	if err != nil {
		return ""
	}
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), " "); ok && k == "hostname" {
			return v
		}
	}
	return ""
}

// resolves asks the system resolver (/etc/hosts, DNS, mDNS, Tailscale's
// MagicDNS...) through getent or, on macOS, dscacheutil, as Go's own
// resolver doesn't see all of these.
func resolves(name string) bool {
	if strings.Trim(name, "0123456789.") == "" {
		// an address has four numbers; getent takes fewer too, "1" for
		// 0.0.0.1, but that is rather a session's name
		return net.ParseIP(name) != nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if p, err := exec.LookPath("getent"); err == nil {
		return command(ctx, p, "hosts", "--", name).Run() == nil
	}
	if p, err := exec.LookPath("dscacheutil"); err == nil {
		// exits 0 either way, and prints nothing for unknown names
		out, _ := command(ctx, p, "-q", "host", "-a", "name", name).Output()
		return len(strings.TrimSpace(string(out))) > 0
	}
	return false
}

// openCommand returns the command that attaches to t, creating the
// session with a login shell if needed. A new session starts where attach
// does: in dir, or as if none was given ("") if that can't be entered.
func openCommand(t target, dir, shell string) *exec.Cmd {
	if t.Host == "local" {
		c := exec.Command("attach", "--", t.Name, shell, "-l")
		if rest, ok := strings.CutPrefix(dir, "~"); ok {
			dir = os.Getenv("HOME") + rest
		}
		// "/." is only found in a directory that can be entered
		if _, err := os.Stat(dir + "/."); dir != "" && err == nil {
			c.Dir = dir
		}
		return c
	}
	// the host is validated, the name of a session that exists can have
	// any characters
	return exec.Command("ssh", "-t", "--", t.Host,
		cdCommand(dir)+"attach -- "+shellQuote(t.Name)+" \"$SHELL\" -l")
}

// cdCommand goes before another command for a shell. What follows runs also
// if there is no such directory. "~" is the home where the shell runs.
func cdCommand(dir string) string {
	if dir == "" {
		return ""
	}
	if rest, ok := strings.CutPrefix(dir, "~"); ok {
		return `cd "$HOME"` + shellQuote(rest) + "; "
	}
	return "cd " + shellQuote(dir) + "; "
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// sessionEndReset puts the terminal back in its initial state when a
// session command returns, as attach does. It is essential (see runSession),
// and a copy of TERMINAL_SETUP in client.c without the title, which a test
// compares:
// kitty keyboard flags on both screens, the cursor saved and restored
// with the main screen, then the modes a program may have set.
const sessionEndReset = "\x1b[?1049h\x1b[<99u\x1b[=0;1u\x1b[?1049l" +
	"\x1b7\x1b[r\x1b8" + // scroll region
	"\x1b[<99u\x1b[=0;1u" + // kitty keyboard protocol
	"\x1b[>4;0m" + // xterm modifyOtherKeys
	"\x1b[?1l\x1b>" + // cursor and keypad keys
	"\x1b[?9l\x1b[?1000l\x1b[?1002l\x1b[?1003l" + // mouse reporting
	"\x1b[?1005l\x1b[?1006l\x1b[?1015l\x1b[?1016l" +
	"\x1b[?1004l" + // focus events
	"\x1b[?2004l" + // bracketed paste
	"\x1b[?2026l" + // synchronized output
	"\x1b[?2031l\x1b[?2048l" + // colour scheme and resize reports
	"\x1b[?7h\x1b[?25h\x1b[0 q\x1b[0m" // wrapping, cursor, attributes

// resumeTokenEnv is set by terminals that can start a program again after
// they were closed (OSC 7577).
const resumeTokenEnv = "OSC7577_TOKEN"

// runSession runs a session command in the terminal after setting its
// title, so the tab names the session rather than staying blank.
//
// When the command returns, the terminal is reset: attach does that when
// it detaches, but not when the connection was lost (the laptop slept,
// the network dropped), and the session's modes would stay on, below
// what the picker sets and undoes for itself: mouse reports and
// Ctrl+C as escape sequences in the next session or the shell left for.
func runSession(c *exec.Cmd, title string, in io.Reader, out io.Writer) error {
	c.Stdin, c.Stdout, c.Stderr = in, out, os.Stderr
	// the token would have the terminal start what runs in the session,
	// instead of the picker
	c.Env = slices.DeleteFunc(c.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, resumeTokenEnv+"=")
	})
	io.WriteString(out, setTitle(title))
	defer io.WriteString(out, sessionEndReset)
	return c.Run()
}

// isSelf tells whether the attach found in PATH is this program, which
// listing local sessions would then start again and again.
func isSelf() bool {
	p, err := exec.LookPath("attach")
	if err != nil {
		return false
	}
	self, err := os.Executable()
	if err != nil {
		return false
	}
	a, err1 := os.Stat(p)
	b, err2 := os.Stat(self)
	return err1 == nil && err2 == nil && os.SameFile(a, b)
}
