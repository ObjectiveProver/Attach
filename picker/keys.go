package main

import (
	"bytes"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// messages for what is typed
type (
	keyMsg  string // a key by its name: "enter", "ctrl+o", "alt+left"
	textMsg string // text, typed or pasted
)

const (
	// A terminal writes the sequence of a key at once. An escape character
	// with nothing after it for this long is the Esc key, and any other
	// sequence that stops halfway isn't going to end.
	sequenceTimeout = 50 * time.Millisecond
	// the same for the end of pasted text, which may come in pieces
	pasteTimeout = time.Second
)

const pasteEnd = "\x1b[201~"

// decoder turns what the terminal sends into keys and text. Sequences that
// aren't keys are dropped whole, so that none of their characters are taken
// for typed ones: mouse and focus reports, and answers to what a session
// asked the terminal just before it was left.
type decoder struct {
	buf   []byte // of a sequence or character that isn't complete
	paste bool   // buf is pasted text
}

// feed takes the next byte and returns the keyMsg or textMsg it completes,
// nil if there is none.
func (d *decoder) feed(b byte) any {
	d.buf = append(d.buf, b)
	if d.paste {
		if text, ok := bytes.CutSuffix(d.buf, []byte(pasteEnd)); ok {
			d.buf, d.paste = nil, false
			return textMsg(text)
		}
		return nil
	}

	s, alt := d.buf, ""
	if s[0] == 0x1b {
		if len(s) == 1 {
			return nil
		}
		switch s[1] {
		case '[':
			return d.control()
		case 'O':
			if len(s) == 2 {
				return nil
			}
			if b < 0x40 || b > 0x7e {
				return d.restart(b)
			}
			d.buf = nil
			return namedKey(letterKeys[b], "")
		case ']', 'P', '_', '^', 'X':
			// a string (OSC, DCS, APC, PM, SOS), up to BEL or ESC \
			if b == 0x07 || b == '\\' && s[len(s)-2] == 0x1b {
				d.buf = nil
			}
			return nil
		case 0x1b:
			d.buf = s[1:]
			return keyMsg("esc")
		}
		alt, s = "alt+", s[1:]
	}

	if s[0] >= utf8.RuneSelf {
		if len(s) > 1 && b < utf8.RuneSelf {
			return d.restart(b) // the character before it was cut short
		}
		if !utf8.FullRune(s) {
			return nil
		}
		r, _ := utf8.DecodeRune(s)
		d.buf = nil
		if r == utf8.RuneError || alt != "" {
			return nil
		}
		return textMsg(string(r))
	}

	d.buf = nil
	switch c := s[0]; {
	case c == '\r' || c == '\n':
		// a newline is Enter pressed before the picker had started, when
		// the terminal still translated it
		return keyMsg(alt + "enter")
	case c == '\t':
		return keyMsg(alt + "tab")
	case c == 0x7f:
		return keyMsg(alt + "backspace")
	case c >= 1 && c <= 26:
		return keyMsg(alt + "ctrl+" + string('a'+rune(c)-1))
	case c < ' ':
		return nil
	case alt != "":
		return keyMsg(alt + string(rune(c)))
	default:
		return textMsg(string(rune(c)))
	}
}

// restart drops what isn't complete, and takes b as the start of something
// new.
func (d *decoder) restart(b byte) any {
	d.buf = nil
	return d.feed(b)
}

var letterKeys = map[byte]string{
	'A': "up", 'B': "down", 'C': "right", 'D': "left", 'H': "home", 'F': "end",
}

var numberKeys = map[string]string{
	"1": "home", "7": "home", "4": "end", "8": "end",
	"3": "delete", "5": "pgup", "6": "pgdown",
}

// control reads a control sequence: ESC [, parameters and a final letter or
// "~".
func (d *decoder) control() any {
	s := d.buf
	if len(s) == 2 {
		return nil
	}
	b := s[len(s)-1]
	// two kinds go on after what would be their final character: the
	// oldest mouse reports with three bytes, F1 to F5 on the Linux console
	// with one
	if more := map[byte]int{'M': 3, '[': 1}[s[2]]; more > 0 {
		if len(s) == 3+more {
			d.buf = nil
		}
		return nil
	}
	if b < 0x20 || b > 0x7e {
		return d.restart(b)
	}
	if b < 0x40 {
		return nil
	}
	params := string(s[2 : len(s)-1])
	d.buf = nil
	num, mods, _ := strings.Cut(params, ";")
	switch {
	case b != '~':
		return namedKey(letterKeys[b], mods)
	case params == "200":
		d.paste = true
		return nil
	}
	return namedKey(numberKeys[num], mods)
}

// namedKey returns the key called name with the modifiers of a sequence, one
// more than the sum of 1 for Shift, 2 for Alt and 4 for Ctrl.
func namedKey(name, mods string) any {
	if name == "" {
		return nil
	}
	if n, err := strconv.Atoi(mods); err == nil && n > 1 {
		for _, m := range []struct {
			bit  int
			name string
		}{{1, "shift+"}, {2, "alt+"}, {4, "ctrl+"}} {
			if (n-1)&m.bit != 0 {
				name = m.name + name
			}
		}
	}
	return keyMsg(name)
}

// timeout is how long to wait for more input before calling expire, 0 if
// nothing is incomplete.
func (d *decoder) timeout() time.Duration {
	switch {
	case d.paste:
		return pasteTimeout
	case len(d.buf) > 0:
		return sequenceTimeout
	}
	return 0
}

// expire gives up waiting for the rest, and returns what there is so far:
// the Esc key, pasted text whose end was lost, or nothing.
func (d *decoder) expire() any {
	s, paste := d.buf, d.paste
	d.buf, d.paste = nil, false
	switch {
	case paste:
		return textMsg(s)
	case string(s) == "\x1b":
		return keyMsg("esc")
	}
	return nil
}
