package main

import (
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestChoose(t *testing.T) {
	tests := []struct {
		query, pick string
		isHost      bool
		def         string
		want        string // host:name, or "!" plus the start of the error
	}{
		{"", "", false, "vm", "!nothing"},
		{"", "vm", false, "vm", "vm:main"},
		{"", "vm:work", false, "vm", "vm:work"},
		{"wo", "vm:work", false, "vm", "vm:work"},
		{"new", "", false, "vm", "new:main"},
		{"box:new", "", false, "vm", "box:new"},
		{":new", "", false, "vm", "vm:new"},
		{":new", "", false, "", "!no host runs attach, type host:new"},
		{":", "vm", false, "vm", "vm:main"},
		// a host typed in full wins over a fuzzy match
		{"claude", "main:claude", true, "vm", "claude:main"},
		{"claude", "main:claude", false, "vm", "main:claude"},
		// so does anything ending in ":"
		{"claude:", "main:claude", false, "vm", "claude:main"},
		// with a ":" the query only wins without a match
		{"box:wo", "box:work", true, "vm", "box:work"},
		{"box:x", "", false, "vm", "box:x"},
		{"vm:a b", "", false, "vm", "!use letters"},
		{"vm:a'b", "", false, "vm", "!use letters"},
		{"-oProxyCommand=x:a", "", false, "vm", "!'-oProxyCommand=x' is not"},
		{"a;b:c", "", false, "vm", "!'a;b' is not"},
		{"user@box.lan:x", "", false, "vm", "user@box.lan:x"},
	}
	for _, tt := range tests {
		got, err := choose(tt.query, tt.pick, tt.isHost, tt.def, "main")
		var s string
		switch {
		case errors.Is(err, errNothing):
			s = "!nothing"
		case err != nil:
			s = "!" + err.Error()
		default:
			s = got.String()
		}
		if s != tt.want && !(strings.HasPrefix(tt.want, "!") && strings.HasPrefix(s, tt.want)) {
			t.Errorf("choose(%q, %q, %v, %q) = %s, want %s", tt.query, tt.pick, tt.isHost, tt.def, s, tt.want)
		}
	}
}

func TestNeedsHostCheck(t *testing.T) {
	if needsHostCheck("box", "") || needsHostCheck("box:", "x:box") || !needsHostCheck("box", "x:box") {
		t.Error("needsHostCheck wrong")
	}
}

func TestParseList(t *testing.T) {
	out := "Active sessions (on host vm)\n" +
		"* Sat\t 2026-12-19 18:01:32\t25283\tmain\n" +
		"  Sat\t 2026-12-19 04:36:38\t17264\tattach\n" +
		"+ Fri\t 2026-12-18 10:00:00\t0\tdone\n"
	got, err := parseList(out)
	if err != nil {
		t.Fatal(err)
	}
	want := []session{
		{"main", true, false, "2026-12-19 18:01:32"},
		{"attach", false, false, "2026-12-19 04:36:38"},
		{"done", false, true, "2026-12-18 10:00:00"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("session %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if s, err := parseList("Active sessions (on host vm)\n"); err != nil || len(s) != 0 {
		t.Errorf("empty list: %v %v", s, err)
	}
	if _, err := parseList("bash: attach: command not found\n"); err == nil {
		t.Error("output without header accepted")
	}
}

func TestIsHost(t *testing.T) {
	// ssh -G: aliases get their HostName, any other name itself with a
	// domain appended by a CanonicalDomains-like default
	config := map[string]string{"work": "10.0.0.5", "jump": "jump.example.com"}
	c := hostCheck{
		hosts: []string{"vm", "local"},
		sshHostname: func(d string) string {
			if h, ok := config[d]; ok {
				return h
			}
			return strings.ToUpper(d)
		},
		resolves: func(n string) bool { return n == "known.lan" },
	}
	for q, want := range map[string]bool{
		"vm":        true,  // listed
		"local":     true,  // listed
		"work":      true,  // alias with its own HostName
		"jump":      true,  // alias
		"known.lan": true,  // resolves
		"main":      false, // nothing
		"-x":        false,
		"a b":       false,
		"":          false,
	} {
		if got := c.isHost(q); got != want {
			t.Errorf("isHost(%q) = %v, want %v", q, got, want)
		}
	}
}

func TestShortTime(t *testing.T) {
	if got := shortTime("2020-01-02 03:04:05"); got != "Jan  2 2020" {
		t.Errorf("got %q", got)
	}
	if got := shortTime("junk"); got != "junk" {
		t.Errorf("got %q", got)
	}
}

func testModel(q string) model {
	m := newModel([]string{"vm", "box", "down"}, "/bin/sh", "main")
	m.width, m.height = 60, 20
	m.hosts[0] = hostEntry{name: "vm", state: hostReady, sessions: []session{{Name: "main"}, {Name: "claude"}}}
	m.hosts[1] = hostEntry{name: "box", state: hostReady, sessions: []session{{Name: "work"}, {Name: "build"}}}
	m.hosts[2] = hostEntry{name: "down", state: hostFailed, err: "ssh failed"}
	m.input.SetValue(q)
	m.rebuild(true)
	return m
}

func TestRows(t *testing.T) {
	m := testModel("")
	if len(m.rows) != 7 || m.selectedKey() != "vm" {
		t.Fatalf("rows %d, selected %q", len(m.rows), m.selectedKey())
	}
	m.move(1)
	m.move(1)
	if m.selectedKey() != "vm:claude" {
		t.Errorf("selected %q", m.selectedKey())
	}

	m = testModel("wrk")
	// box heads its matching session without being selectable, the
	// failed host is hidden while filtering
	var keys []string
	for _, r := range m.rows {
		keys = append(keys, r.key)
	}
	if strings.Join(keys, " ") != "box box:work" || m.rows[0].selectable {
		t.Errorf("rows %v", keys)
	}
	if m.selectedKey() != "box:work" {
		t.Errorf("selected %q", m.selectedKey())
	}
	if tg, err, _ := m.target(); err != nil || tg.String() != "box:work" {
		t.Errorf("target %v %v", tg, err)
	}

	m = testModel(":new")
	if tg, err, pending := m.target(); err != nil || pending || tg.String() != "vm:new" {
		t.Errorf("target %v %v %v", tg, err, pending)
	}
	if !strings.Contains(m.hint(), "new session") {
		t.Errorf("hint %q", m.hint())
	}
	if v := ansi.Strip(m.View().Content); !strings.Contains(v, "→ vm:new (new session)") {
		t.Errorf("view:\n%s", v)
	}
}

// The picker titles the tab, and a session opened from it starts with
// its own title, so a detached session's title doesn't stay.
func TestTitles(t *testing.T) {
	if v := testModel("").View(); v.WindowTitle != pickerTitle {
		t.Errorf("picker title %q", v.WindowTitle)
	}
	var out strings.Builder
	c := titled{exec.Command("true"), "vm:work"}
	c.SetStdout(&out)
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	if out.String() != "\x1b]2;vm:work\x07" {
		t.Errorf("session title %q", out.String())
	}
}
