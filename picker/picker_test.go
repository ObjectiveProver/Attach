package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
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
		// a session that exists may have a name that can't be typed
		{"", "vm:my work", false, "vm", "vm:my work"},
		{"my", "vm:my work", false, "vm", "vm:my work"},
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
	if needsHostCheck("box", "") || needsHostCheck("", "box") || needsHostCheck("box:", "x:box") || !needsHostCheck("box", "x:box") {
		t.Error("needsHostCheck wrong")
	}
}

// A session's row says what state it is in.
func TestSessionState(t *testing.T) {
	m := testModel("")
	m.hosts[0] = hostEntry{name: "vm", state: hostReady, sessions: []session{
		{Name: "used", Attached: true}, {Name: "over", Exited: true}, {Name: "stopped", Stuck: true}, {Name: "idle"},
	}}
	m.rebuild(true)
	rows := plain(strings.Join(m.View(), "\n"))
	for name, state := range map[string]string{"used": "attached", "over": "exited", "stopped": "not answering"} {
		if !regexp.MustCompile(name + ` +` + state).MatchString(rows) {
			t.Errorf("%s isn't %s:\n%s", name, state, rows)
		}
	}
}

func TestParseList(t *testing.T) {
	out := "Active sessions (on host vm)\n" +
		"* Sat\t 2026-12-19 18:01:32\t25283\tmain\n" +
		"  Sat\t 2026-12-19 04:36:38\t17264\tattach\n" +
		"+ Fri\t 2026-12-18 10:00:00\t0\tdone\n" +
		"? Thu\t 2026-12-17 09:00:00\t-\tstopped\n"
	got, err := parseList(out)
	if err != nil {
		t.Fatal(err)
	}
	want := []session{
		{Name: "main", Attached: true, Started: "2026-12-19 18:01:32"},
		{Name: "attach", Started: "2026-12-19 04:36:38"},
		{Name: "done", Exited: true, Started: "2026-12-18 10:00:00"},
		{Name: "stopped", Stuck: true, Started: "2026-12-17 09:00:00"},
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
	out = "Welcome to vm\n" + out + "  Fri\t 2026-12-18 10:00:00\t7\ta\x1b[31mb\n"
	if s, err := parseList(out); err != nil || len(s) != 4 {
		t.Errorf("after a greeting: %v %v", s, err)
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
		resolves: func(n string) bool {
			return n == "known.lan" || n[0] <= '9' && resolves(n)
		},
	}
	for q, want := range map[string]bool{
		"vm":        true,  // listed
		"local":     true,  // listed
		"work":      true,  // alias with its own HostName
		"jump":      true,  // alias
		"known.lan": true,  // resolves
		"10.0.0.7":  true,  // address
		"1":         false, // a number is no address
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
	m.input.set(q)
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
	if tg, err, _ := m.target(false); err != nil || tg.String() != "box:work" {
		t.Errorf("target %v %v", tg, err)
	}

	m = testModel(":new")
	if tg, err, pending := m.target(false); err != nil || pending != pendingNothing || tg.String() != "vm:new" {
		t.Errorf("target %v %v %v", tg, err, pending)
	}
	if !strings.Contains(m.hint(), "new session") {
		t.Errorf("hint %q", m.hint())
	}
	if v := plain(strings.Join(m.View(), "\n")); !strings.Contains(v, "→ vm:new (new session)") {
		t.Errorf("view:\n%s", v)
	}
}

// plain removes the styles from rendered text.
func plain(s string) string {
	return regexp.MustCompile("\x1b\\[[0-9;]*m").ReplaceAllString(s, "")
}

// Pressing Enter twice looks up once whether the query is a host, and opens
// one session. (TestTypedForSession has the same with a session that opens
// at once.)
func TestEnterTwice(t *testing.T) {
	m, _ := testModel("vm:main").Update(keyMsg("enter"))
	if m.opening == nil || m.opening.String() != "vm:main" {
		t.Errorf("opening %v", m.opening)
	}
	m, _ = m.Update(openedMsg{target{"vm", "main"}, nil})
	if m.opening != nil {
		t.Error("still opening after the session returned")
	}
	m.hosts = testModel("").hosts
	m.rebuild(false)
	if m, _ = m.Update(keyMsg("enter")); m.opening == nil {
		t.Error("nothing opens after a session returned")
	}

	m, first := testModel("wrk").Update(keyMsg("enter"))
	m, second := m.Update(keyMsg("enter"))
	if first == nil || second != nil || m.opening != nil || !strings.Contains(m.hint(), "looking up") {
		t.Errorf("lookups %v, %v, opening %v, hint %q", first != nil, second != nil, m.opening, m.hint())
	}
	if m, _ := m.Update(hostCheckMsg{"wrk", false}); m.opening == nil {
		t.Error("not opened after the lookup")
	}
	// another key takes Enter back
	m, _ = m.Update(keyMsg("down"))
	if m, _ := m.Update(hostCheckMsg{"wrk", false}); m.opening != nil {
		t.Error("opened although a key was pressed since")
	}
}

// Enter pressed before the hosts have answered waits for them: the query may
// match a session, and :name goes to the first host rather than the fastest.
func TestEnterWhileLoading(t *testing.T) {
	load := func(m model, h string, names ...string) model {
		var s []session
		for _, n := range names {
			s = append(s, session{Name: n})
		}
		m, _ = m.Update(listedMsg{m.gen, h, s, nil})
		return m
	}
	start := func(q string) model {
		m := newModel([]string{"vm", "box"}, "/bin/sh", "main")
		m.input.set(q)
		m.rebuild(true)
		m, _ = m.Update(keyMsg("enter"))
		if m.opening != nil {
			t.Errorf("%q opened before any host answered", q)
		}
		return m
	}

	m := load(start("work"), "vm")
	if m.opening != nil {
		t.Error("work opened before box answered")
	}
	m.isHost["work"] = false
	if m = load(m, "box", "work"); m.opening == nil || len(m.hosts) != 2 {
		t.Errorf("opening %v, hosts %v", m.opening, m.hosts)
	}

	m = load(start(":new"), "box")
	if m.opening != nil {
		t.Error(":new opened on the fastest host")
	}
	if m = load(m, "vm"); m.opening == nil {
		t.Error(":new not opened")
	}

	// what names its host doesn't wait
	for _, q := range []string{"box:new", "other:", "vm"} {
		m := newModel([]string{"vm", "box"}, "/bin/sh", "main")
		m.input.set(q)
		m.rebuild(true)
		if m, _ = m.Update(keyMsg("enter")); m.opening == nil {
			t.Errorf("%q waits", q)
		}
	}
}

// The spinner ticks once at a time, and stops when all hosts have answered: an
// open picker that waits for a key does nothing.
func TestSpinner(t *testing.T) {
	m := testModel("")
	fetched := len(m.fetch())
	if n := len(m.listAll()); n != fetched+1 {
		t.Errorf("%d commands for %d hosts", n, fetched)
	}
	if n := len(m.listAll()); n != fetched {
		t.Errorf("%d commands for %d hosts with the spinner on", n, fetched)
	}
	m, cmds := m.Update(spinMsg{})
	if len(cmds) != 1 {
		t.Errorf("%d commands while hosts load", len(cmds))
	}
	m.hosts = testModel("").hosts
	if _, cmds := m.Update(spinMsg{}); len(cmds) != 0 {
		t.Errorf("%d commands after all have answered", len(cmds))
	}
}

// Pasted text filters the list as typed text does.
func TestPaste(t *testing.T) {
	m, _ := testModel("").Update(textMsg("box:new\n"))
	if tg, err, _ := m.target(false); err != nil || tg.String() != "box:new" {
		t.Errorf("query %q opens %v %v", m.query(), tg, err)
	}
}

// A process ssh leaves behind with its output open doesn't hold up the list.
func TestListLeftover(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\nsleep 5 &\necho 'Active sessions (on host vm)'\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	start := time.Now()
	if _, err := listHost("vm"); err != nil {
		t.Error(err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("took %v", d)
	}
}

func TestOpenCommand(t *testing.T) {
	c := openCommand(target{"vm", "it's $HOME"}, "", "/bin/sh")
	// what the shell there makes of it
	out, err := exec.Command("sh", "-c", `attach() { printf '%s|' "$@"; }; SHELL=/bin/zsh; `+c.Args[len(c.Args)-1]).Output()
	if err != nil || string(out) != "--|it's $HOME|/bin/zsh|-l|" {
		t.Errorf("got %q, %v", out, err)
	}
}

func TestHostGivenTwice(t *testing.T) {
	m := newModel([]string{"vm", "box", "vm"}, "/bin/sh", "main")
	if len(m.hosts) != 2 {
		t.Errorf("hosts %v", m.hosts)
	}
}

// Ctrl+o opens the query as typed, also if it matches a session.
func TestOpenAsTyped(t *testing.T) {
	for q, want := range map[string]string{
		"box:wor": "box:wor", // not box:work
		":wor":    "vm:wor",
		"work":    "work:main",
		"":        "",
	} {
		m := testModel(q)
		m.memory = memory{}
		tg, err, wait := m.target(true)
		if wait != pendingNothing || (err == nil) != (want != "") || err == nil && tg.String() != want {
			t.Errorf("%q opens %v %v, want %q", q, tg, err, want)
		}
		if m, _ = m.Update(keyMsg("ctrl+o")); (m.opening != nil) != (want != "") {
			t.Errorf("%q: opening %v", q, m.opening)
		}
	}
	m := testModel("box:wor")
	if h := plain(m.hint()); h != " → box:work · Ctrl+o box:wor" {
		t.Errorf("hint %q", h)
	}
	if h := plain(testModel("box:work").hint()); strings.Contains(h, "Ctrl+o") {
		t.Errorf("hint %q", h)
	}
}

// Ctrl+l opens the last session again, and the hint offers it unless the
// session has ended, or may have and its host hasn't answered.
func TestReopen(t *testing.T) {
	lost := exec.Command("sh", "-c", "exit 255").Run()
	// the picker after a session returned, with vm's sessions listed again
	// unless names is nil
	back := func(tg target, err error, names []string) model {
		m, _ := testModel("").Update(openedMsg{tg, err})
		if names != nil {
			var s []session
			for _, n := range names {
				s = append(s, session{Name: n})
			}
			m, _ = m.Update(listedMsg{m.gen, "vm", s, nil})
		}
		return m
	}
	work, other := target{"vm", "work"}, target{"new", "x"}
	for _, tt := range []struct {
		name  string
		m     model
		hint  string // its end
		opens string // by Ctrl+l, or "!" plus the hint then
	}{
		{"none opened yet", testModel(""), " → vm:main", ""},
		{"lost", back(work, lost, nil), " no connection to vm:work · Ctrl+l Reconnect", "vm:work"},
		{"lost, listed", back(work, lost, []string{"work"}), " no connection to vm:work · Ctrl+l Reconnect", "vm:work"},
		{"lost, gone since", back(work, lost, []string{}), " → vm:main (new session)", "!vm:work has ended"},
		{"returned", back(work, nil, nil), " asking hosts", "vm:work"},
		{"detached", back(work, nil, []string{"main", "work"}), " → vm:main · Ctrl+l Reconnect to vm:work", "vm:work"},
		{"same as Enter", back(target{"vm", "main"}, nil, []string{"main"}), " → vm:main · Ctrl+l Reconnect to vm:main", "vm:main"},
		{"ended", back(work, nil, []string{"main"}), " → vm:main", "!vm:work has ended"},
		{"local", back(target{"local", "x"}, lost, []string{"main"}), " → vm:main · Ctrl+l Reconnect to local:x", "local:x"},
		{"host not listed", back(other, lost, []string{"main"}), " no connection to new:x · Ctrl+l Reconnect", "new:x"},
	} {
		if h := plain(tt.m.hint()); !strings.HasSuffix(h, tt.hint) {
			t.Errorf("%s: hint %q, want %q", tt.name, h, tt.hint)
		}
		m, _ := tt.m.Update(keyMsg("ctrl+l"))
		got := ""
		if m.opening != nil {
			got = m.opening.String()
		}
		if want, isErr := strings.CutPrefix(tt.opens, "!"); isErr {
			if h := plain(m.hint()); got != "" || h != " "+want {
				t.Errorf("%s: opens %q, hint %q, want %q", tt.name, got, h, want)
			}
		} else if got != tt.opens {
			t.Errorf("%s: opens %q, want %q", tt.name, got, tt.opens)
		}
	}

	// other keys put the message away, not the offer, whether vm has
	// answered or not
	hint := func(when string, m model, want string) {
		t.Helper()
		if h := plain(m.hint()); h != want {
			t.Errorf("%s: hint %q, want %q", when, h, want)
		}
	}
	const offer = " · Ctrl+l Reconnect to vm:work"
	m := back(work, lost, []string{"main", "work"})
	m, _ = m.Update(keyMsg("down"))
	hint("after a key", m, " → vm:main"+offer)
	m, _ = m.Update(textMsg("mai"))
	hint("while filtering", m, " → vm:main"+offer)
	if m, _ = m.Update(keyMsg("ctrl+l")); m.opening == nil || *m.opening != work {
		t.Errorf("while filtering: opening %v", m.opening)
	}
	m, _ = back(work, lost, nil).Update(textMsg("vm:work"))
	hint("not answered", m, " → vm:work"+offer)

	// nor does asking the hosts again, until the session turns out to be gone
	m = back(work, nil, []string{"main", "work"})
	m, _ = m.Update(keyMsg("ctrl+r"))
	if h := plain(m.hint()); !strings.HasSuffix(h, offer) {
		t.Errorf("asking again: hint %q", h)
	}
	m, _ = m.Update(listedMsg{m.gen, "vm", []session{{Name: "main"}}, nil})
	hint("ended", m, " → vm:main")

	// in a narrow window the offer is what stays
	m = back(work, nil, []string{"main", "work"})
	m, _ = m.Update(textMsg("vm:wor"))
	hint("wide", m, " → vm:work · Ctrl+o vm:wor"+offer)
	for w, want := range map[int]string{
		50: " → vm:work · Ctrl+o vm:wor · Ctrl+l Reconnect",
		40: " → vm:work · Ctrl+o … · Ctrl+l Reconnect",
	} {
		m.width = w
		hint(fmt.Sprint(w, " columns"), m, want)
	}
}

// A session starts with its own title, and the terminal is reset when its
// command returns.
func TestRunSession(t *testing.T) {
	var out strings.Builder
	if err := runSession(exec.Command("true"), "vm:work", nil, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "\x1b]2;vm:work\x07"+sessionEndReset {
		t.Errorf("session title %q", out.String())
	}
}

// The reset is written twice, in C and in Go: a mode added to one belongs in
// the other too.
func TestResetMatchesClient(t *testing.T) {
	src, err := os.ReadFile("../client.c")
	if err != nil {
		t.Fatal(err)
	}
	// the strings of a macro, which goes on while lines end with a backslash
	macro := func(name string) string {
		_, def, ok := strings.Cut(string(src), "#define "+name+" ")
		if !ok {
			t.Fatalf("no %s in client.c", name)
		}
		var b strings.Builder
		for line := range strings.Lines(def) {
			for _, m := range regexp.MustCompile(`"([^"]*)"`).FindAllStringSubmatch(line, -1) {
				b.WriteString(strings.ReplaceAll(m[1], `\033`, "\x1b"))
			}
			if !strings.HasSuffix(line, "\\\n") {
				break
			}
		}
		return b.String()
	}
	want := strings.TrimPrefix(macro("TERMINAL_SETUP"), "\x1b[22;0t") + macro("TERMINAL_RESET_MODES")
	if sessionEndReset != want {
		t.Errorf("sessionEndReset is\n%q, client.c has\n%q", sessionEndReset, want)
	}
}

func TestMemory(t *testing.T) {
	r := memory{filepath.Join(t.TempDir(), "state", "hosts")}
	if r.load() != nil {
		t.Fatal("hosts before any were added")
	}
	for _, h := range []string{"vm", "box", "vm", "user@new.lan"} {
		if _, err := r.add(h); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.forget("box"); err != nil {
		t.Fatal(err)
	}
	// hand edits that aren't host names never reach ssh
	f, _ := os.OpenFile(r.path, os.O_WRONLY|os.O_APPEND, 0)
	f.WriteString("\n# note\n-oProxyCommand=x\n  spaced  \n")
	f.Close()
	if got := strings.Join(r.load(), " "); got != "vm user@new.lan spaced" {
		t.Errorf("hosts %q", got)
	}
}

// A host a session is opened on is listed and remembered from then on,
// however the session ended, unless the host can't be listed.
func TestOpenRemembers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hosts")
	back := func(m model, h string, err error) model {
		m, _ = m.Update(openedMsg{target{h, "x"}, err})
		return m
	}
	listed := func(m model, h string, err error) model {
		m, _ = m.Update(listedMsg{m.gen, h, nil, err})
		return m
	}
	remembered := func(m model) string { return strings.Join(m.memory.load(), " ") }

	m := testModel("new:x")
	m.memory = memory{path}
	m.open(false)
	if len(m.hosts) != 4 || m.hosts[3].name != "new" || remembered(m) != "new" {
		t.Fatalf("hosts %v, remembered %q", m.hosts, remembered(m))
	}
	// a session ending with 255, as ssh's own errors do, or a command
	// that couldn't be started doesn't tell the host is wrong
	m = back(m, "new", exec.Command("sh", "-c", "exit 255").Run())
	m = back(m, "new", errors.New("could not start"))
	m = listed(m, "new", nil)
	if len(m.hosts) != 4 || m.hosts[3].state != hostReady || remembered(m) != "new" {
		t.Fatalf("after exit: hosts %v, remembered %q", m.hosts, remembered(m))
	}
	// once listed, a host that's down stays
	m = listed(m, "new", errors.New("ssh failed"))
	if len(m.hosts) != 4 || m.hosts[3].state != hostFailed || remembered(m) != "new" {
		t.Errorf("down: hosts %v, remembered %q", m.hosts, remembered(m))
	}

	// a listed host isn't remembered again
	m = testModel("vm:x")
	m.memory = memory{path}
	m.open(false)
	if len(m.hosts) != 3 || remembered(m) != "new" {
		t.Errorf("hosts %v, remembered %q", m.hosts, remembered(m))
	}

	// a host that can't be listed after its first session isn't kept
	m = testModel("typo:x")
	m.memory = memory{path}
	m.open(false)
	m = back(m, "typo", nil)
	m = listed(m, "typo", errors.New("ssh failed"))
	if len(m.hosts) != 3 || remembered(m) != "new" {
		t.Errorf("unreachable: hosts %v, remembered %q", m.hosts, remembered(m))
	}
	if !strings.Contains(m.hint(), "typo: ssh failed, not kept") {
		t.Errorf("hint %q", m.hint())
	}

	// unless another picker has remembered it since this one started
	m = testModel("new:x")
	m.memory = memory{path}
	m.open(false)
	m = back(m, "new", nil)
	m = listed(m, "new", errors.New("ssh failed"))
	if len(m.hosts) != 4 || remembered(m) != "new" {
		t.Errorf("remembered elsewhere: hosts %v, remembered %q", m.hosts, remembered(m))
	}
}
