package main

import (
	"os"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// style is how text looks. Only the terminal's theme colors, its default
// foreground and background, and text attributes are used, so the picker
// follows the terminal theme and its changes.
type style struct {
	color              int // foreground, 0 for the default one
	bold, dim, reverse bool
}

const (
	red = 31 + iota
	green
	yellow
	blue
	magenta
	cyan
)

// see https://no-color.org
var noColor = os.Getenv("NO_COLOR") != ""

func (s style) render(text string) string {
	var codes []string
	if s.bold {
		codes = append(codes, "1")
	}
	if s.dim {
		codes = append(codes, "2")
	}
	if s.reverse {
		codes = append(codes, "7")
	}
	if s.color != 0 && !noColor {
		codes = append(codes, strconv.Itoa(s.color))
	}
	if text == "" || len(codes) == 0 {
		return text
	}
	return "\x1b[" + strings.Join(codes, ";") + "m" + text + "\x1b[m"
}

// dimmed is the same style, dim.
func (s style) dimmed() style {
	s.dim = true
	return s
}

// wide has the characters that take two columns: East Asian ones and emoji.
// It is close enough to line up names, not a complete table.
var wide = &unicode.RangeTable{
	R16: []unicode.Range16{
		{0x1100, 0x115f, 1}, {0x231a, 0x231b, 1}, {0x23e9, 0x23ec, 1}, {0x23f0, 0x23f3, 3},
		{0x25fd, 0x25fe, 1}, {0x2614, 0x2615, 1}, {0x2648, 0x2653, 1}, {0x267f, 0x2693, 20},
		{0x26a1, 0x26a1, 1}, {0x26aa, 0x26ab, 1}, {0x26bd, 0x26be, 1}, {0x26c4, 0x26c5, 1},
		{0x26ce, 0x26d4, 6}, {0x26ea, 0x26ea, 1}, {0x26f2, 0x26f3, 1}, {0x26f5, 0x26fa, 5},
		{0x26fd, 0x2705, 8}, {0x270a, 0x270b, 1}, {0x2728, 0x274c, 36}, {0x274e, 0x274e, 1},
		{0x2753, 0x2755, 1}, {0x2757, 0x2757, 1}, {0x2795, 0x2797, 1}, {0x27b0, 0x27bf, 15},
		{0x2b1b, 0x2b1c, 1}, {0x2b50, 0x2b55, 5}, {0x2e80, 0x303e, 1}, {0x3041, 0x3247, 1},
		{0x3250, 0x4dbf, 1}, {0x4e00, 0xa4cf, 1}, {0xa960, 0xa97f, 1}, {0xac00, 0xd7a3, 1},
		{0xf900, 0xfaff, 1}, {0xfe10, 0xfe19, 1}, {0xfe30, 0xfe6f, 1}, {0xff01, 0xff60, 1},
		{0xffe0, 0xffe6, 1},
	},
	R32: []unicode.Range32{
		{0x1f18e, 0x1f18e, 1}, {0x1f191, 0x1f19a, 1}, {0x1f200, 0x1f320, 1}, {0x1f32d, 0x1f335, 1},
		{0x1f337, 0x1f37c, 1}, {0x1f37e, 0x1f393, 1}, {0x1f3a0, 0x1f3ca, 1}, {0x1f3cf, 0x1f3d3, 1},
		{0x1f3e0, 0x1f3f0, 1}, {0x1f3f4, 0x1f3f4, 1}, {0x1f3f8, 0x1f43e, 1}, {0x1f440, 0x1f440, 1},
		{0x1f442, 0x1f4fc, 1}, {0x1f4ff, 0x1f53d, 1}, {0x1f54b, 0x1f54e, 1}, {0x1f550, 0x1f567, 1},
		{0x1f57a, 0x1f57a, 1}, {0x1f595, 0x1f596, 1}, {0x1f5a4, 0x1f5a4, 1}, {0x1f5fb, 0x1f64f, 1},
		{0x1f680, 0x1f6c5, 1}, {0x1f6cc, 0x1f6cc, 1}, {0x1f6d0, 0x1f6d2, 1}, {0x1f6d5, 0x1f6df, 1},
		{0x1f6eb, 0x1f6ec, 1}, {0x1f6f4, 0x1f6fc, 1}, {0x1f7e0, 0x1f7f0, 1}, {0x1f90c, 0x1f93a, 1},
		{0x1f93c, 0x1f945, 1}, {0x1f947, 0x1f9ff, 1}, {0x1fa70, 0x1faff, 1}, {0x20000, 0x3fffd, 1},
	},
}

// runeWidth returns how many columns a character takes. Characters that
// combine with the one before them take none.
func runeWidth(r rune) int {
	switch {
	case r < 0x300:
		return 1
	case unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf):
		return 0
	case unicode.Is(wide, r):
		return 2
	}
	return 1
}

// styleEnd returns the length of the style sequence s starts with, 0 if it
// doesn't start with one.
func styleEnd(s string) int {
	if !strings.HasPrefix(s, "\x1b[") {
		return 0
	}
	return strings.IndexByte(s, 'm') + 1
}

// textWidth returns how many columns rendered text takes.
func textWidth(s string) int {
	w := 0
	for len(s) > 0 {
		if n := styleEnd(s); n > 0 {
			s = s[n:]
			continue
		}
		r, n := utf8.DecodeRuneInString(s)
		w += runeWidth(r)
		s = s[n:]
	}
	return w
}

// truncate cuts rendered text to w columns, the last of them an ellipsis.
// Styles that were cut into still end.
func truncate(s string, w int) string {
	if textWidth(s) <= w {
		return s
	}
	var b strings.Builder
	used, cut := 0, false
	for len(s) > 0 {
		if n := styleEnd(s); n > 0 {
			b.WriteString(s[:n])
			s = s[n:]
			continue
		}
		r, n := utf8.DecodeRuneInString(s)
		if !cut && used+runeWidth(r) > w-1 {
			cut = true
			if w > 0 {
				b.WriteString("…")
			}
		}
		if !cut {
			b.WriteString(s[:n])
			used += runeWidth(r)
		}
		s = s[n:]
	}
	return b.String()
}

// spread puts left and right at the two ends of a line w wide, cutting
// the left one if both don't fit.
func spread(left, right string, w int) string {
	lw, rw := textWidth(left), textWidth(right)
	if lw+rw+1 > w {
		left = truncate(left, max(0, w-rw-1))
		lw = textWidth(left)
	}
	return left + strings.Repeat(" ", max(1, w-lw-rw)) + right
}
