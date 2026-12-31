package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
	"unsafe"
)

// These tests run the picker in a terminal of its own (a pty), with an ssh
// and a shell that are scripts, and look at what the terminal shows, the
// modes it is left in and who gets the keys. The picker is this test
// program, started again with PICKER_TEST set.

func TestMain(m *testing.M) {
	// two ways to crash: in the background, and while drawing
	crashing := newModel([]string{"vm"}, os.Getenv("SHELL"), defaultSession)
	switch os.Getenv("PICKER_TEST") {
	case "":
		os.Exit(m.Run())
	case "crash in cmd":
		crashing.check.sshHostname = func(string) string { panic("on purpose") }
	case "crash in view":
		crashing.rows = []row{{host: 99}}
	default:
		main()
	}
	if err := run(crashing); err != nil {
		fmt.Println("attach-picker:", err)
	}
	loginShell(os.Getenv("SHELL"))
}

// tty is the outside of the terminal the picker runs in.
type tty struct {
	t      *testing.T
	home   string
	args   []string // of the picker
	pty    *os.File // where the terminal app is
	inside *os.File // the same device as the picker's stdin
	before syscall.Termios
	cmd    *exec.Cmd
	exited chan struct{}

	mu      sync.Mutex
	written []byte // all that the terminal was sent
}

const fakeSSH = `#!/bin/sh
for last; do :; done
case "$1" in
-G) sleep 0.2; echo "hostname $last";;
-n) for arg; do test "$arg" != -- || break; shift; done
	test ! -e "$HOME/down" || exit 255
	echo "Active sessions (on host x)"
	cat "$HOME/sessions" 2>/dev/null;;
*) echo "$last" >> "$HOME/opened"; . "$HOME/session";;
esac
`

const list = "  Sat\t 2026-12-19 18:01:32\t1\tmain\n" +
	"* Sat\t 2026-12-19 18:01:32\t1\twork\n" +
	"  Sat\t 2026-12-19 18:01:32\t1\t日本語\n"

// newTTY makes a terminal of 24 rows and 80 columns. session is the script
// that a session is, run where ssh would.
func newTTY(t *testing.T, session string) *tty {
	t.Helper()
	pty, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	var unlock, n int32
	conn, err := pty.SyscallConn() // Fd would make reads wait after Close
	if err != nil {
		t.Fatal(err)
	}
	conn.Control(func(fd uintptr) {
		syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCSPTLCK, uintptr(unsafe.Pointer(&unlock)))
		syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCGPTN, uintptr(unsafe.Pointer(&n)))
	})
	inside, err := os.OpenFile("/dev/pts/"+strconv.Itoa(int(n)), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	c := &tty{t: t, home: t.TempDir(), args: []string{"vm"}, pty: pty, inside: inside, exited: make(chan struct{})}
	c.resize(80, 24)
	c.before = c.settings()

	bin := filepath.Join(c.home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	c.file(".local/bin/ssh", fakeSSH)
	c.file("shell", "#!/bin/sh\necho SHELL STARTED \"$@\"\nread line\n")
	c.file("sessions", list)
	c.file("session", session)

	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := pty.Read(buf)
			c.mu.Lock()
			c.written = append(c.written, buf[:n]...)
			c.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("screen:\n%s", c.screen().text())
		}
		pty.Close()
		inside.Close()
		if c.cmd != nil {
			select {
			case <-c.exited:
			case <-time.After(2 * time.Second):
				c.cmd.Process.Kill()
				t.Error("still running after the terminal was closed")
			}
		}
	})
	return c
}

func (c *tty) file(name, content string) {
	if err := os.WriteFile(filepath.Join(c.home, name), []byte(content), 0o755); err != nil {
		c.t.Fatal(err)
	}
}

func (c *tty) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(c.home, name))
	return string(b)
}

// start runs the picker, listing the host vm unless args were changed.
func (c *tty) start(mode string) *tty {
	c.t.Helper()
	self, err := os.Executable()
	if err != nil {
		c.t.Fatal(err)
	}
	c.cmd = exec.Command(self, c.args...)
	c.cmd.Env = []string{"PICKER_TEST=" + mode, "HOME=" + c.home, "PATH=" + filepath.Join(c.home, ".local", "bin") + ":" + os.Getenv("PATH"),
		"SHELL=" + filepath.Join(c.home, "shell"), "GOTRACEBACK=all"}
	c.cmd.Stdin, c.cmd.Stdout, c.cmd.Stderr = c.inside, c.inside, c.inside
	c.cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := c.cmd.Start(); err != nil {
		c.t.Fatal(err)
	}
	go func() {
		c.cmd.Wait()
		close(c.exited)
	}()
	return c
}

// run80x24 starts the picker and waits for its list.
func run80x24(t *testing.T, session string) *tty {
	t.Helper()
	c := newTTY(t, session).start("main")
	c.shows("日本語")
	return c
}

func (c *tty) typed(s string) {
	c.t.Helper()
	if _, err := c.pty.WriteString(s); err != nil {
		c.t.Fatal(err)
	}
}

func (c *tty) until(what string, ok func() bool) {
	c.t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			c.t.Fatalf("waited in vain for %s", what)
		}
	}
}

func (c *tty) shows(text string) {
	c.t.Helper()
	c.until(strconv.Quote(text), func() bool { return strings.Contains(c.screen().text(), text) })
}

func (c *tty) opened() string { return c.read("opened") }

func (c *tty) resize(w, h int) {
	s := struct{ Rows, Cols, X, Y uint16 }{uint16(h), uint16(w), 0, 0}
	if err := ioctl(c.inside, syscall.TIOCSWINSZ, unsafe.Pointer(&s)); err != nil {
		c.t.Fatal(err)
	}
}

func (c *tty) settings() (s syscall.Termios) {
	if err := ioctl(c.inside, getTermios, unsafe.Pointer(&s)); err != nil {
		c.t.Fatal(err)
	}
	return s
}

// leftClean waits for the shell, and checks that the terminal is as it was
// before the picker.
func (c *tty) leftClean() {
	c.t.Helper()
	c.shows("SHELL STARTED -l")
	if now := c.settings(); now != c.before {
		c.t.Errorf("terminal settings %+v, were %+v", now, c.before)
	}
	s := c.screen()
	for mode, on := range s.modes {
		if on != (mode == "7" || mode == "25") {
			c.t.Errorf("mode %s left %v", mode, on)
		}
	}
	if s.kitty[0] != 0 || s.kitty[1] != 0 || s.title != "" {
		c.t.Errorf("keyboard flags %v and title %q left", s.kitty, s.title)
	}
}

// emulated is what a terminal makes of the output: only what the picker and
// these tests write is known.
type emulated struct {
	cells [2][50][200]rune // main and alternate screen
	modes map[string]bool
	kitty [2]int // entries on the stack of each screen
	title string
	alt   int
}

func (c *tty) screen() *emulated {
	c.mu.Lock()
	out := string(c.written)
	c.mu.Unlock()
	s := &emulated{modes: map[string]bool{}}
	x, y := 0, 0
	for len(out) > 0 {
		r, n := utf8.DecodeRuneInString(out)
		switch {
		case strings.HasPrefix(out, "\x1b]"):
			end := strings.IndexByte(out, 0x07)
			if end < 0 {
				return s
			}
			s.title = strings.TrimPrefix(out[:end], "\x1b]2;")
			n = end + 1
		case strings.HasPrefix(out, "\x1b["):
			end := strings.IndexFunc(out[2:], func(r rune) bool { return r >= 0x40 })
			if end < 0 {
				return s
			}
			param, final := out[2:2+end], out[2+end]
			n = 3 + end
			switch {
			case final == 'H':
				fmt.Sscanf(param+";1", "%d;%d", &y, &x)
				y, x = y-1, x-1
			case final == 'J':
				s.cells[s.alt] = [50][200]rune{}
			case final == 'K':
				s.cells[s.alt][y] = [200]rune{}
			case final == 'u' && param[0] == '>':
				s.kitty[s.alt]++
			case final == 'u' && param[0] == '<':
				count, _ := strconv.Atoi(param[1:])
				s.kitty[s.alt] = max(0, s.kitty[s.alt]-max(1, count))
			case final == 'h' || final == 'l':
				mode := strings.TrimPrefix(param, "?")
				s.modes[mode] = final == 'h'
				if mode == "1049" {
					s.alt = map[byte]int{'h': 1, 'l': 0}[final]
				}
			}
		case r == 0x1b:
			n = min(2, len(out))
		case r == '\r':
			x = 0
		case r == '\n':
			y = min(y+1, 49)
		case r >= ' ' && x < 199:
			s.cells[s.alt][y][x] = r
			x += runeWidth(r)
		}
		out = out[n:]
	}
	return s
}

func (s *emulated) lines() []string {
	var lines []string
	for _, row := range s.cells[s.alt] {
		var b strings.Builder
		for x := 0; x < len(row); x++ {
			if row[x] == 0 {
				b.WriteByte(' ')
				continue
			}
			b.WriteRune(row[x])
			x += runeWidth(row[x]) - 1
		}
		lines = append(lines, strings.TrimRight(b.String(), " "))
	}
	return lines
}

func (s *emulated) text() string { return strings.TrimRight(strings.Join(s.lines(), "\n"), "\n") }

// However the picker is left, the terminal is as it was before.
func TestLeavesTerminalClean(t *testing.T) {
	for name, key := range map[string]string{"Esc": "\x1b", "Ctrl+c": "\x03"} {
		t.Run(name, func(t *testing.T) {
			c := run80x24(t, "")
			if s := c.screen(); s.alt != 1 || s.title != pickerTitle || s.modes["25"] || !s.modes["2004"] {
				t.Errorf("picker without its modes: %v, title %q", s.modes, s.title)
			}
			c.typed(key)
			c.leftClean()
		})
	}
	t.Run("SIGTERM", func(t *testing.T) {
		c := run80x24(t, "")
		c.cmd.Process.Signal(syscall.SIGTERM)
		c.leftClean()
	})
	t.Run("crash in cmd", func(t *testing.T) {
		c := newTTY(t, "").start("crash in cmd")
		c.shows("日本語")
		c.typed("w\r") // looks up whether w is a host
		c.shows("crashed: on purpose")
		c.leftClean()
	})
	t.Run("crash in view", func(t *testing.T) {
		c := newTTY(t, "").start("crash in view")
		c.shows("crashed: runtime error: index out of range")
		c.leftClean()
	})
}

// A session that ends without cleaning up, as when its connection is lost,
// leaves nothing behind for the picker, the next session or the shell.
func TestSessionLeavesModes(t *testing.T) {
	c := run80x24(t, `stty raw -echo
printf '\033[?1000h\033[?1006h\033[?1004h\033[?1h\033[>5u\033[?1049h\033[>1u\033]2;mine\007'
exit 255`)
	c.typed("\r")
	c.shows("no connection to vm:main · Ctrl+l Reconnect")
	s := c.screen()
	for _, mode := range []string{"1000", "1006", "1004", "1"} {
		if s.modes[mode] {
			t.Errorf("mode %s still on in the picker", mode)
		}
	}
	if s.title != pickerTitle || s.alt != 1 || s.modes["25"] {
		t.Errorf("not the picker's screen again: title %q, modes %v", s.title, s.modes)
	}
	c.typed("\x1b")
	c.leftClean()
}

// What is typed after the key that opens a session is for the session, down
// to the first character, and what it didn't take isn't for the picker.
func TestTypedForSession(t *testing.T) {
	t.Run("read by it", func(t *testing.T) {
		c := run80x24(t, `read line; echo "$line" > "$HOME/got"`)
		c.typed("\rhello there\n")
		c.until("the session's input", func() bool { return c.read("got") != "" })
		if got := c.read("got"); got != "hello there\n" {
			t.Errorf("the session got %q", got)
		}
	})
	t.Run("after a lookup", func(t *testing.T) {
		c := run80x24(t, `echo ready; read line; echo "$line" > "$HOME/got"`)
		c.typed("wrk\r") // opens once it is known that no host has that name
		c.shows("ready")
		c.typed("hello\n")
		c.until("the session's input", func() bool { return c.read("got") != "" })
		if got := c.read("got"); got != "hello\n" || !strings.Contains(c.opened(), "'work'") {
			t.Errorf("%q got %q", c.opened(), got)
		}
	})
	t.Run("not read", func(t *testing.T) {
		c := run80x24(t, `echo connecting; sleep 0.3; exit 255`)
		c.typed("\r\rrm -r\rbox:x\r")
		c.shows("no connection to vm:main · Ctrl+l Reconnect")
		c.shows("日本語")
		time.Sleep(100 * time.Millisecond)
		if n := strings.Count(c.opened(), "\n"); n != 1 {
			t.Errorf("%d sessions opened:\n%s", n, c.opened())
		}
		c.shows(placeholder)
	})
}

// Ctrl+l goes back to a session whose connection was lost, as often as it
// takes, and to one that was detached from.
func TestReconnect(t *testing.T) {
	c := run80x24(t, `n=$(grep -c . "$HOME/opened"); echo "in session, time $n"
test "$n" != 2 || exit 255
read line
test "$n" != 1 || exit 255`)
	c.typed("vm:work\r")
	c.shows("in session, time 1")
	c.typed("\n")
	c.shows("no connection to vm:work · Ctrl+l Reconnect")
	c.typed("\x0c") // still no network
	c.until("the second try", func() bool { return strings.Count(c.opened(), "\n") == 2 })
	c.shows("no connection to vm:work · Ctrl+l Reconnect")
	c.typed("\x0c")
	c.shows("in session, time 3")
	c.typed("\n")
	c.shows("→ vm:main · Ctrl+l Reconnect to vm:work")
	c.typed("box:x")
	c.shows("→ box:x · Ctrl+l Reconnect to vm:work")
	c.typed("\x0c")
	c.shows("in session, time 4")
	c.typed("\n")
	c.shows("日本語")
	if got, want := c.opened(), strings.Repeat("attach -- 'work' \"$SHELL\" -l\n", 4); got != want {
		t.Errorf("opened\n%swant\n%s", got, want)
	}
}

// Keys pressed while the terminal is still opening are not lost, Enter
// included.
func TestTypedBeforeStart(t *testing.T) {
	c := newTTY(t, `echo in session; read line`)
	c.typed("box:new\r")
	c.start("main")
	c.shows("in session")
	if got := c.opened(); got != "attach -- 'new' \"$SHELL\" -l\n" {
		t.Errorf("opened %q", got)
	}
}

// Ctrl+c while ssh still connects, when the terminal makes it a signal for
// everything that runs there, ends ssh and brings the list back.
func TestInterruptConnecting(t *testing.T) {
	c := run80x24(t, `trap - INT; echo "connecting, time $(grep -c . "$HOME/opened")"; exec sleep 30`)
	for i := range 2 {
		c.typed("\r")
		c.shows(fmt.Sprintf("connecting, time %d", i+1))
		c.typed("\x03")
		c.shows("日本語")
	}
	c.typed("\x1b")
	c.leftClean()
}

// SIGTERM to the picker doesn't take the terminal away from a session.
func TestTerminateInSession(t *testing.T) {
	c := run80x24(t, `echo in session; read line; echo "$line" > "$HOME/got"`)
	c.typed("\r")
	c.shows("in session")
	c.cmd.Process.Signal(syscall.SIGTERM)
	time.Sleep(50 * time.Millisecond)
	c.typed("still here\n")
	c.shows("日本語")
	if got := c.read("got"); got != "still here\n" {
		t.Errorf("the session got %q", got)
	}
}

// A session gets the terminal's title, and the picker takes it back.
func TestTitles(t *testing.T) {
	c := run80x24(t, `read line`)
	c.typed("\r")
	c.until("the session's title", func() bool { return c.screen().title == "vm:main" })
	c.typed("\n")
	c.until("the picker's title", func() bool { return c.screen().title == pickerTitle })
}

func TestResize(t *testing.T) {
	c := run80x24(t, `echo in session; read line`)
	fits := func(w, h int) {
		t.Helper()
		c.until(fmt.Sprintf("a screen of %dx%d", w, h), func() bool {
			lines := c.screen().lines()
			for i, l := range lines {
				if i >= h && l != "" || textWidth(l) > w {
					return false
				}
			}
			// the rule under the filter goes up to a column from the edge
			return h < 2 || w < 3 || textWidth(lines[1]) == w-1
		})
	}
	fits(80, 24)
	for _, size := range [][2]int{{120, 40}, {40, 10}, {20, 5}, {1, 1}, {2, 3}, {60, 20}} {
		c.resize(size[0], size[1])
		fits(size[0], size[1])
	}
	c.shows("日本語")
	// also while a session has the terminal
	c.typed("\r")
	c.shows("in session")
	c.resize(100, 30)
	c.typed("\n")
	c.shows("日本語")
	fits(100, 30)
}

// The right column is in line, also after characters that are two columns
// wide.
func TestColumns(t *testing.T) {
	c := run80x24(t, "")
	for _, l := range c.screen().lines() {
		if strings.Contains(l, "18:01") && textWidth(l) != 79 {
			t.Errorf("%d columns: %q", textWidth(l), l)
		}
	}
}

func TestKeysInTerminal(t *testing.T) {
	t.Run("sequence in pieces", func(t *testing.T) {
		c := run80x24(t, "")
		c.typed("\x1b")
		time.Sleep(10 * time.Millisecond)
		c.typed("[B")
		c.shows("→ vm:main")
		c.typed("\x1b[B")
		c.shows("→ vm:work")
	})
	t.Run("paste", func(t *testing.T) {
		c := run80x24(t, `read line`)
		c.typed("\x1b[200~box:new\n")
		time.Sleep(100 * time.Millisecond)
		c.typed("\x1b[201~")
		c.shows("→ box:new")
		if c.opened() != "" {
			t.Error("a pasted newline opened a session")
		}
		c.typed("\r")
		c.until("the session", func() bool { return strings.Contains(c.opened(), "'new'") })
	})
	t.Run("not keys", func(t *testing.T) {
		c := run80x24(t, "")
		// answers to a colour, a version and a device query, then mouse
		// and focus reports
		c.typed("\x1b]11;rgb:0000/0000/0000\x1b\\\x1bP>|term 1.0\x1b\\\x1b[?62;4c" +
			"\x1b[<35;10;5M\x1b[M !!\x1b[I\x1b[O")
		time.Sleep(100 * time.Millisecond)
		c.typed("w")
		c.shows("❯ w ")
		c.shows("→ vm:work")
	})
}

// A host that is down is shown, and its answer after a refresh.
func TestRefresh(t *testing.T) {
	c := newTTY(t, "")
	c.file("down", "")
	c.start("main")
	c.shows("ssh failed")
	os.Remove(filepath.Join(c.home, "down"))
	c.typed("\x12")
	c.shows("日本語")
}

func (c *tty) config(text string) {
	c.t.Helper()
	if err := os.MkdirAll(filepath.Join(c.home, ".config", "attach-picker"), 0o755); err != nil {
		c.t.Fatal(err)
	}
	c.file(".config/attach-picker/config", text)
}

// Without arguments the hosts listed are those in the config file, not the
// remembered ones, and a change shows after a refresh.
func TestHostsFromConfig(t *testing.T) {
	c := newTTY(t, "")
	c.args = nil
	c.config("version 2\nbox\nvm ~/projects\n")
	if err := os.MkdirAll(filepath.Join(c.home, ".local", "state", "attach-picker"), 0o755); err != nil {
		t.Fatal(err)
	}
	c.file(".local/state/attach-picker/hosts", "remembered\n")
	c.start("main")
	hosts := func() string {
		var names []string
		for _, l := range c.screen().lines() {
			for _, h := range []string{"box", "vm", "new", "remembered", "local"} {
				if strings.TrimSpace(strings.TrimPrefix(l, "▌")) == h {
					names = append(names, h)
				}
			}
		}
		return strings.Join(names, " ")
	}
	c.until("the hosts of the file", func() bool { return hosts() == "box vm" })
	c.config("version 2\nvm\nnew\n")
	c.typed("\x12")
	c.until("the changed hosts", func() bool { return hosts() == "vm new" })
}

// --check-config asks before it writes, and what it wrote is right.
func TestCheckConfigInTerminal(t *testing.T) {
	c := newTTY(t, "")
	c.args = []string{checkOption}
	c.config("vm ~/projects\n")
	c.start("main")
	c.shows("Update it? [Y/n]")
	if got := c.read(".config/attach-picker/config"); got != "vm ~/projects\n" {
		t.Errorf("before the answer: %q", got)
	}
	c.typed("\n")
	c.shows("is right (version 2)")
	<-c.exited
	if got := c.read(".config/attach-picker/config"); !strings.HasPrefix(got, "version 2\n\nvm ~/projects\n") {
		t.Errorf("after it: %q", got)
	}
	if status := c.cmd.ProcessState.ExitCode(); status != 0 {
		t.Errorf("status %d", status)
	}
}

// The directory in the config file is where ssh is told to start a session.
func TestDirectoryFromConfig(t *testing.T) {
	c := newTTY(t, "")
	c.config("version 2\nvm ~/projects\nvm:work /srv/work\n")
	c.start("main")
	c.shows("日本語")
	for _, open := range []struct{ typed, command string }{
		{"\r", `cd "$HOME"'/projects'; attach -- 'main' "$SHELL" -l`},
		{"vm:work\r", `cd '/srv/work'; attach -- 'work' "$SHELL" -l`},
	} {
		c.typed(open.typed)
		c.until(open.command, func() bool { return strings.HasSuffix(c.opened(), open.command+"\n") })
		c.shows("日本語")
	}
}

// Nothing is written while nothing happens.
func TestIdle(t *testing.T) {
	c := run80x24(t, "")
	time.Sleep(300 * time.Millisecond)
	length := func() int {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.written)
	}
	before := length()
	time.Sleep(500 * time.Millisecond)
	if after := length(); after != before {
		t.Errorf("%d bytes written", after-before)
	}
}

// The picker ends with its terminal.
func TestHangup(t *testing.T) {
	c := run80x24(t, "")
	c.pty.Close()
	select {
	case <-c.exited:
	case <-time.After(2 * time.Second):
		t.Error("still running")
	}
}

// Without a terminal there is a message, and the shell.
func TestNoTerminal(t *testing.T) {
	c := newTTY(t, "")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "vm")
	cmd.Env = []string{"PICKER_TEST=main", "HOME=" + c.home, "SHELL=" + filepath.Join(c.home, "shell")}
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) || !strings.Contains(string(out), "not started in a terminal") ||
		!strings.Contains(string(out), "SHELL STARTED -l") {
		t.Errorf("%v, output %q", err, out)
	}
}
