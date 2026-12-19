package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
)

// session is one line of attach's session list.
type session struct {
	Name     string
	Attached bool   // a client is attached ("*")
	Exited   bool   // its command has ended ("+")
	Started  string // creation time on its host, "2026-12-19 18:01:32"
}

// listCommand returns the command that lists host's sessions.
func listCommand(ctx context.Context, host string) *exec.Cmd {
	if host == "local" {
		return exec.CommandContext(ctx, "attach")
	}
	return exec.CommandContext(ctx, "ssh", "-n", "-o", "ConnectTimeout=3",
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
// "* Sat\t 2026-12-19 18:01:32\t25283\tmain". Without the header attach
// didn't run.
func parseList(out string) ([]session, error) {
	sc := bufio.NewScanner(strings.NewReader(out))
	if !sc.Scan() || !strings.HasPrefix(sc.Text(), "Active sessions") {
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
		}
		if s.Name != "" {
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
	out, err := exec.CommandContext(ctx, "ssh", "-G", "--", dest).Output()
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
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if p, err := exec.LookPath("getent"); err == nil {
		return exec.CommandContext(ctx, p, "hosts", "--", name).Run() == nil
	}
	if p, err := exec.LookPath("dscacheutil"); err == nil {
		// exits 0 either way, and prints nothing for unknown names
		out, _ := exec.CommandContext(ctx, p, "-q", "host", "-a", "name", name).Output()
		return len(strings.TrimSpace(string(out))) > 0
	}
	return false
}

// openCommand returns the command that attaches to t, creating the
// session with a login shell if needed.
func openCommand(t target, shell string) *exec.Cmd {
	if t.Host == "local" {
		return exec.Command("attach", "--", t.Name, shell, "-l")
	}
	// host and name are validated, so single quotes suffice
	return exec.Command("ssh", "-t", "--", t.Host,
		"attach -- '"+t.Name+"' \"$SHELL\" -l")
}

// titled runs a session command after setting the terminal title, so
// the tab names the session rather than staying blank. (Bubble Tea
// clears the picker's title when it hands over the terminal.)
type titled struct {
	*exec.Cmd
	title string
}

func (c titled) SetStdin(r io.Reader)  { c.Stdin = r }
func (c titled) SetStdout(w io.Writer) { c.Stdout = w }
func (c titled) SetStderr(w io.Writer) { c.Stderr = w }

func (c titled) Run() error {
	// what tea.ExecProcess does too: the token resumes the picker, not
	// the session
	c.Env = slices.DeleteFunc(c.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, ansi.ProgramResumeTokenEnv+"=")
	})
	io.WriteString(c.Stdout, ansi.SetWindowTitle(c.title))
	return c.Cmd.Run()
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
