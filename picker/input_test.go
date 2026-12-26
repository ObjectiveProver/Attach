package main

import (
	"reflect"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// decode feeds all of s, and then lets what is left expire.
func decode(s string) []any {
	var d decoder
	var got []any
	for i := range len(s) {
		if msg := d.feed(s[i]); msg != nil {
			got = append(got, msg)
		}
	}
	if d.timeout() > 0 {
		if msg := d.expire(); msg != nil {
			got = append(got, msg)
		}
	}
	return got
}

func TestDecoder(t *testing.T) {
	type k = keyMsg
	type x = textMsg
	for in, want := range map[string][]any{
		"a é日":         {x("a"), x(" "), x("é"), x("日")},
		"\r\n\t\x7f":   {k("enter"), k("enter"), k("tab"), k("backspace")},
		"\x0f\x12\x08": {k("ctrl+o"), k("ctrl+r"), k("ctrl+h")},
		"\x00\x1c":     nil,
		// Esc alone, before another one and before a key
		"\x1b":          {k("esc")},
		"\x1b\x1b":      {k("esc"), k("esc")},
		"\x1b\x1b[A":    {k("esc"), k("up")},
		"\x1bb\x1b\x7f": {k("alt+b"), k("alt+backspace")},
		"\x1bé":         nil,
		// both forms of the arrows, modifiers, the numbered keys
		"\x1b[A\x1bOB":                   {k("up"), k("down")},
		"\x1b[1;5C\x1b[1;3D":             {k("ctrl+right"), k("alt+left")},
		"\x1b[1;2A\x1b[1;6A":             {k("shift+up"), k("ctrl+shift+up")},
		"\x1b[H\x1b[1~\x1b[4~\x1bOF":     {k("home"), k("home"), k("end"), k("end")},
		"\x1b[3~\x1b[3;5~\x1b[5~\x1b[6~": {k("delete"), k("ctrl+delete"), k("pgup"), k("pgdown")},
		// no keys: focus, mouse in two forms, F1 on the Linux console,
		// F5, and answers to queries
		"\x1b[I\x1b[Ox":                    {x("x")},
		"\x1b[<35;10;5Mx\x1b[<0;1;1mx":     {x("x"), x("x")},
		"\x1b[M !!x\x1b[M\x1b\r\nx":        {x("x"), x("x")},
		"\x1b[[Ax":                         {x("x")},
		"\x1b[15~x":                        {x("x")},
		"\x1b]11;rgb:1/2/3\x07x":           {x("x")},
		"\x1b]11;rgb:1/2/3\x1b\\x":         {x("x")},
		"\x1bP>|xterm(1)\x1b\\\x1b[?1;2cx": {x("x")},
		"\x1b_Gi=1;OK\x1b\\x":              {x("x")},
		// cut short: nothing of them is typed, and the next key counts
		"\x1b[1;":        nil,
		"\x1b]11;rgb:":   nil,
		"\x1b[1;\x1b[A":  {k("up")},
		"\x1b[1;\r":      {k("enter")},
		"\x1bO\x1b[A":    {k("up")},
		"\xe6\x97a":      {x("a")},
		"\xe6\x97\x1b[A": {k("up")},
		"\xffa\x80b":     {x("a"), x("b")},
		"\xe6\x97":       nil,
		// a paste is one text, whatever is in it; without its end it
		// still counts
		"\x1b[200~a\r\x1b[A\x03b\x1b[201~c": {x("a\r\x1b[A\x03b"), x("c")},
		"\x1b[200~\x1b[201~\r":              {x(""), k("enter")},
		"\x1b[200~abc":                      {x("abc")},
	} {
		if got := decode(in); !reflect.DeepEqual(got, want) {
			t.Errorf("%q gives %#v, want %#v", in, got, want)
		}
	}
}

// Whatever arrives, the decoder comes back to a state where keys work.
func FuzzDecoder(f *testing.F) {
	for _, s := range []string{"\x1b[1;5A", "\x1b]0;x\x07", "\x1b[200~x\x1b[201~", "\x1b[M abc", "é\x1bO", "\x1b[[A"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		var d decoder
		var l line
		for _, b := range in {
			waited := d.timeout() > 0
			switch msg := d.feed(b).(type) {
			case textMsg:
				if !d.paste && !waited && strings.ContainsFunc(string(msg), unicode.IsControl) {
					t.Errorf("typed %q", msg)
				}
				l.insert(string(msg))
			case keyMsg:
				l.key(msg)
			}
			if l.pos < 0 || l.pos > len(l.text) {
				t.Fatalf("cursor at %d of %d", l.pos, len(l.text))
			}
		}
		if s := l.value(); !utf8.ValidString(s) || strings.ContainsFunc(s, unicode.IsControl) {
			t.Errorf("line %q", s)
		}
		if w := textWidth(l.view(20)); w > 20 {
			t.Errorf("%d columns for %q", w, l.value())
		}
		d.expire()
		if d.timeout() != 0 || d.feed('\r') != keyMsg("enter") {
			t.Error("Enter doesn't work after it")
		}
	})
}

// The line is written with "|" for the cursor.
func TestLine(t *testing.T) {
	for _, tt := range []struct{ from, key, want string }{
		{"ab|", "left", "a|b"},
		{"|ab", "left", "|ab"},
		{"ab|", "right", "ab|"},
		{"a|b", "home", "|ab"},
		{"a|b", "ctrl+e", "ab|"},
		{"a日|b", "backspace", "a|b"},
		{"|ab", "backspace", "|ab"},
		{"a|b", "delete", "a|"},
		{"ab|", "delete", "ab|"},
		{"a|b", "ctrl+u", "|b"},
		{"a|b", "ctrl+k", "a|"},
		{"one two  |three", "ctrl+w", "one |three"},
		{"|one", "ctrl+w", "|one"},
		{"one|  two three", "alt+d", "one| three"},
		{"one| ", "alt+d", "one|"},
		{"one two|", "alt+left", "one |two"},
		{"|one two", "alt+right", "one| two"},
		{"a|b", "ctrl+x", "a|b"},
		{"|", "ctrl+w", "|"},
	} {
		before, after, _ := strings.Cut(tt.from, "|")
		l := line{text: []rune(before + after), pos: len([]rune(before))}
		l.key(keyMsg(tt.key))
		if got := string(l.text[:l.pos]) + "|" + string(l.text[l.pos:]); got != tt.want {
			t.Errorf("%s in %q gives %q, want %q", tt.key, tt.from, got, tt.want)
		}
	}

	var l line
	l.set("ad")
	l.key("left")
	copied := l
	l.insert("b\tc\x1b\xff\r\n")
	if l.value() != "ab c  d" || l.pos != 6 || copied.value() != "ad" {
		t.Errorf("line %q, cursor at %d, copy %q", l.value(), l.pos, copied.value())
	}
}

// Text that doesn't fit is shown around the cursor, which is always seen.
func TestLineView(t *testing.T) {
	const cursor = "\x1b[7m"
	for _, tt := range []struct {
		text string
		pos  int
		want string
	}{
		{"abc", 3, "abc" + cursor + " \x1b[m"},
		{"abc", 1, "a" + cursor + "b\x1b[mc"},
		{"abcdefgh", 8, "efgh" + cursor + " \x1b[m"},
		{"abcdefgh", 0, cursor + "a\x1b[mbcde"},
		{"日本語", 3, "本語" + cursor + " \x1b[m"},
		{"日本語", 2, "本" + cursor + "語\x1b[m"},
	} {
		l := line{[]rune(tt.text), tt.pos}
		if got := l.view(5); got != tt.want {
			t.Errorf("%q at %d shows %q, want %q", tt.text, tt.pos, got, tt.want)
		}
	}
}

func TestTruncate(t *testing.T) {
	red := style{color: red}.render
	for _, tt := range []struct {
		s    string
		w    int
		want string
	}{
		{"abc", 3, "abc"},
		{"abcd", 3, "ab…"},
		{red("abcd") + "e", 3, "\x1b[31mab…\x1b[m"},
		{"日本語", 5, "日本…"},
		{"日本語", 4, "日…"},
		{"e\u0301e\u0301", 2, "e\u0301e\u0301"},
		{"abc", 1, "…"},
		{"abc", 0, ""},
	} {
		if got := truncate(tt.s, tt.w); got != tt.want {
			t.Errorf("%q in %d is %q, want %q", tt.s, tt.w, got, tt.want)
		}
	}
	if got := spread("abcdef", "xy", 7); got != "abc… xy" {
		t.Errorf("spread gives %q", got)
	}
}

func TestFuzzyMatch(t *testing.T) {
	at, _, ok := fuzzyMatch("wk", "box:work")
	if !ok || !reflect.DeepEqual(at, []int{4, 7}) {
		t.Errorf("wk at %v, %v", at, ok)
	}
	if at, _, ok := fuzzyMatch("wx", "box:work"); ok || at != nil {
		t.Errorf("wx at %v, %v", at, ok)
	}
	// longer strings and later matches count less, neighbours more
	for _, better := range [][3]string{{"main", "vm:main", "vm:main-old"}, {"wo", "vm:work", "vm:w-foo"}, {"B", "box", "vm:abc"}} {
		_, a, ok1 := fuzzyMatch(better[0], better[1])
		_, b, ok2 := fuzzyMatch(better[0], better[2])
		if !ok1 || !ok2 || a <= b {
			t.Errorf("%s: %s has %d (%v), %s has %d (%v)", better[0], better[1], a, ok1, better[2], b, ok2)
		}
	}
}
