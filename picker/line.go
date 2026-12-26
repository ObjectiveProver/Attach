package main

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// line is an editable line of text. Its text is replaced when it changes,
// never written to, so copies of a line don't affect each other.
type line struct {
	text []rune
	pos  int // of the cursor
}

func (l line) value() string { return string(l.text) }

// set replaces the text and puts the cursor at its end.
func (l *line) set(s string) {
	l.text = []rune(s)
	l.pos = len(l.text)
}

// insert adds text at the cursor. Newlines and tabs become spaces, other
// control characters are left out.
func (l *line) insert(s string) {
	add := []rune(strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case r == utf8.RuneError || unicode.IsControl(r):
			return -1
		}
		return r
	}, s))
	l.text = slices.Concat(l.text[:l.pos], add, l.text[l.pos:])
	l.pos += len(add)
}

// remove deletes the text between two positions, and leaves the cursor there.
func (l *line) remove(from, to int) {
	l.text = slices.Concat(l.text[:from], l.text[to:])
	l.pos = from
}

// wordLeft and wordRight are where the word next to the cursor starts and
// ends. Words are separated by spaces.
func (l line) wordLeft() int {
	i := l.pos
	for i > 0 && unicode.IsSpace(l.text[i-1]) {
		i--
	}
	for i > 0 && !unicode.IsSpace(l.text[i-1]) {
		i--
	}
	return i
}

func (l line) wordRight() int {
	i := l.pos
	for i < len(l.text) && unicode.IsSpace(l.text[i]) {
		i++
	}
	for i < len(l.text) && !unicode.IsSpace(l.text[i]) {
		i++
	}
	return i
}

// key does what an editing key does, and ignores all others.
func (l *line) key(k keyMsg) {
	end := len(l.text)
	switch k {
	case "left", "ctrl+b":
		l.pos = max(0, l.pos-1)
	case "right", "ctrl+f":
		l.pos = min(end, l.pos+1)
	case "home", "ctrl+a":
		l.pos = 0
	case "end", "ctrl+e":
		l.pos = end
	case "alt+left", "ctrl+left", "alt+b":
		l.pos = l.wordLeft()
	case "alt+right", "ctrl+right", "alt+f":
		l.pos = l.wordRight()
	case "backspace", "ctrl+h":
		l.remove(max(0, l.pos-1), l.pos)
	case "delete", "ctrl+d":
		l.remove(l.pos, min(end, l.pos+1))
	case "alt+backspace", "alt+ctrl+h", "ctrl+w":
		l.remove(l.wordLeft(), l.pos)
	case "alt+delete", "ctrl+delete", "alt+d":
		l.remove(l.pos, l.wordRight())
	case "ctrl+u":
		l.remove(0, l.pos)
	case "ctrl+k":
		l.remove(l.pos, end)
	}
}

// view shows the text with the cursor as a reversed character, in up to w
// columns: of longer text the part up to the cursor.
func (l line) view(w int) string {
	text, pos := l.text, l.pos
	if pos == len(text) {
		text = slices.Concat(text, []rune{' '})
	}
	used := 0
	for _, r := range text[:pos+1] {
		used += runeWidth(r)
	}
	from, to := 0, pos+1
	for ; used > w && from < pos; from++ {
		used -= runeWidth(text[from])
	}
	for ; to < len(text) && used+runeWidth(text[to]) <= w; to++ {
		used += runeWidth(text[to])
	}
	return string(text[from:pos]) + stCursor.render(string(text[pos])) + string(text[pos+1:to])
}
