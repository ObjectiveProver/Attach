package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// What the picker's screen needs. Leaving undoes all of it, in reverse.
//
// The keyboard protocols are switched off rather than used: every key the
// picker knows has a plain form, and those are the same in all terminals. The
// kitty flags are pushed on the alternate screen's own stack, so whatever
// was set before is back afterwards. Without wrapping, a line whose width was
// misjudged is cut at the edge instead of moving the ones below.
const (
	screenEnter = "\x1b[?1049h" + // alternate screen
		"\x1b[>0u\x1b[>4;0m" + // kitty and xterm keyboard protocols off
		"\x1b[?2004h" + // bracketed paste
		"\x1b[?25l\x1b[?7l" // no cursor, no wrapping
	screenLeave = "\x1b[?7h\x1b[?25h" +
		"\x1b[?2004l" +
		"\x1b[<u" +
		"\x1b[?1049l"
)

func setTitle(title string) string { return "\x1b]2;" + title + "\x07" }

// terminal is the one the picker runs in. Nothing reads from it in the
// background: input is only taken between wait and readByte, one byte at a
// time, so what is typed after the key that opens a session is left for
// that session.
type terminal struct {
	in, out *os.File
	saved   syscall.Termios // settings from before the picker
	entered bool
	height  int
	shown   []string // lines on the screen, nil when that isn't known
	// a byte written to wakeup[1] ends a wait
	wakeup [2]int
}

func openTerminal(in, out *os.File) (*terminal, error) {
	t := &terminal{in: in, out: out}
	if ioctl(in, getTermios, unsafe.Pointer(&t.saved)) != nil || !isTerminal(out) {
		return nil, errors.New("not started in a terminal")
	}
	if err := syscall.Pipe(t.wakeup[:]); err != nil {
		return nil, err
	}
	for _, fd := range t.wakeup {
		syscall.CloseOnExec(fd)
	}
	return t, nil
}

func isTerminal(f *os.File) bool {
	var s syscall.Termios
	return ioctl(f, getTermios, unsafe.Pointer(&s)) == nil
}

func ioctl(f *os.File, req uintptr, arg unsafe.Pointer) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), req, uintptr(arg)); e != 0 {
		return e
	}
	return nil
}

// enter takes the terminal for the picker's screen. With discard, input not
// read so far is dropped: after a session, that was typed for the session.
func (t *terminal) enter(discard bool) error {
	raw := t.saved
	raw.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP |
		syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON
	raw.Oflag &^= syscall.OPOST
	raw.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	raw.Cflag &^= syscall.CSIZE | syscall.PARENB
	raw.Cflag |= syscall.CS8
	raw.Cc[syscall.VMIN], raw.Cc[syscall.VTIME] = 1, 0
	req := uintptr(setTermios)
	if discard {
		req = setTermiosDiscard
	}
	if err := ioctl(t.in, req, unsafe.Pointer(&raw)); err != nil {
		return fmt.Errorf("terminal settings: %w", err)
	}
	t.entered, t.shown = true, nil
	return t.write(screenEnter + setTitle(pickerTitle))
}

// leave gives the terminal back as it was before the picker, not as it was
// before the last enter: a session that was killed may have left it raw.
func (t *terminal) leave() {
	if !t.entered {
		return
	}
	t.entered = false
	t.write(setTitle("") + screenLeave)
	ioctl(t.in, setTermios, unsafe.Pointer(&t.saved))
}

func (t *terminal) write(s string) error {
	_, err := t.out.WriteString(s)
	return err
}

// size returns the terminal's columns and rows, 80x24 if it doesn't know.
// The screen is drawn anew after it, as terminals move lines around when
// they are resized.
func (t *terminal) size() (w, h int) {
	var s struct{ Rows, Cols, X, Y uint16 }
	ioctl(t.out, syscall.TIOCGWINSZ, unsafe.Pointer(&s))
	w, h = int(s.Cols), int(s.Rows)
	if w == 0 || h == 0 {
		w, h = 80, 24
	}
	t.height, t.shown = h, nil
	return w, h
}

// draw shows lines from the top of the screen, writing only those that
// changed. Each one is erased before it is written, not after: the cursor
// stays on the last column of a full line, and erasing from there would take
// its last character. The whole update is shown at once by terminals that
// know synchronized output (2026).
func (t *terminal) draw(lines []string) error {
	lines = lines[:min(len(lines), t.height)]
	var b strings.Builder
	if t.shown == nil {
		b.WriteString("\x1b[2J")
	}
	for i, l := range lines {
		if i >= len(t.shown) || t.shown[i] != l {
			fmt.Fprintf(&b, "\x1b[%d;1H\x1b[2K%s", i+1, l)
		}
	}
	for i := len(lines); i < len(t.shown); i++ {
		fmt.Fprintf(&b, "\x1b[%d;1H\x1b[2K", i+1)
	}
	if b.Len() == 0 {
		return nil
	}
	t.shown = lines
	return t.write("\x1b[?2026h" + b.String() + "\x1b[?2026l")
}

// wake ends the current wait, or the next one.
func (t *terminal) wake() { syscall.Write(t.wakeup[1], []byte{0}) }

// wait returns when there is input, when wake was called (once for every
// call), or with neither after timeout. 0 waits without end.
func (t *terminal) wait(timeout time.Duration) (input, woken bool, err error) {
	in, wake := int(t.in.Fd()), t.wakeup[0]
	for {
		var set syscall.FdSet
		bits := int(unsafe.Sizeof(set.Bits[0])) * 8
		set.Bits[in/bits] |= 1 << (in % bits)
		set.Bits[wake/bits] |= 1 << (wake % bits)
		var limit *syscall.Timeval
		if timeout > 0 {
			tv := syscall.NsecToTimeval(int64(timeout))
			limit = &tv
		}
		err := selectRead(max(in, wake)+1, &set, limit)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return false, false, fmt.Errorf("waiting for input: %w", err)
		}
		input = set.Bits[in/bits]&(1<<(in%bits)) != 0
		woken = set.Bits[wake/bits]&(1<<(wake%bits)) != 0
		if woken {
			syscall.Read(wake, make([]byte, 1))
		}
		return input, woken, nil
	}
}

// readByte returns the next byte of input, which wait has announced. An
// error means that the terminal is gone.
func (t *terminal) readByte() (byte, error) {
	var b [1]byte
	if _, err := t.in.Read(b[:]); err != nil {
		return 0, fmt.Errorf("reading input: %w", err)
	}
	return b[0], nil
}
