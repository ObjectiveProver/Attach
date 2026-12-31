package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseConfig(t *testing.T) {
	for _, c := range []struct{ line, dirs, err string }{
		{"vm", "", ""},
		{"vm ~/projects", "vm=~/projects", ""},
		{"  vm:work \t /srv/my app \r", "vm:work=/srv/my app", ""},
		{"vm ~", "vm=~", ""},
		{"vm /srv/a#b", "vm=/srv/a#b", ""},
		{"vm projects", "", "a directory starts with / or ~/"},
		{"vm ~other/projects", "", "a directory starts with / or ~/"},
		{"vm '/srv'", "", "a directory starts with / or ~/"},
		{"vm:work", "", "no directory for vm:work"},
		{"vm: /srv", "", "'vm:' is not a host or host:session"},
		{":work /srv", "", "':work' is not a host or host:session"},
		{"-oProxyCommand=x /srv", "", "'-oProxyCommand=x' is not a host or host:session"},
		{"box /other", "", "box is already set above"},
		{"version 2", "", "version is already set above"},
		{"  # vm ~/projects", "", ""},
		{"", "", ""},
	} {
		got, problems := parseConfig("version 2\nbox /box\n" + c.line + "\nbox:x /x\nlast")
		var dirs []string
		for k, d := range got.dirs {
			if k != "box" && k != "box:x" {
				dirs = append(dirs, k+"="+d)
			}
		}
		hosts := []string{"box", "vm", "last"}
		if c.line == "" || c.err != "" || strings.HasPrefix(c.line, "  #") {
			hosts = []string{"box", "last"}
		}
		if strings.Join(dirs, " ") != c.dirs || len(got.dirs) != len(dirs)+2 || !slices.Equal(got.hosts, hosts) || got.version != 2 {
			t.Errorf("%q: got %+v", c.line, got)
		}
		want := "[]"
		if c.err != "" {
			want = "[line 3: " + c.err + "]"
		}
		if fmt.Sprint(problems) != want {
			t.Errorf("%q: %v", c.line, problems)
		}
	}
}

func TestConfigVersion(t *testing.T) {
	for _, c := range []struct {
		text     string
		version  int
		hosts    string
		problems string
	}{
		{"version 2\nvm\n", 2, "vm", "[]"},
		{"# note\n\nvm\n version\t2 \r\n", 2, "vm", "[]"},
		{"version 2\nversion\n", 2, "version", "[]"},
		{"version /srv\n", 1, "version", "[]"},
		{"", 1, "", "[]"},
		{"vm /srv\n", 1, "vm", "[]"},
		{"version 1\nvm /srv\nbox\n", 1, "vm", "[line 3: no directory for box]"},
		{"vm\nversion 3\n", 0, "", "[line 2: version 3 is newer than this attach-picker, which knows up to 2]"},
		{"version 0\nvm\n", 0, "", "[line 1: '0' is not a version]"},
		{"version two\nvm\n", 0, "", "[line 1: 'two' is not a version]"},
		{"version = 2\nvm\n", 0, "", "[line 1: '= 2' is not a version]"},
		{"version 99999999999999999999\nvm\n", 0, "", "[line 1: '99999999999999999999' is not a version]"},
	} {
		got, problems := parseConfig(c.text)
		if got.version != c.version || strings.Join(got.hosts, " ") != c.hosts || fmt.Sprint(problems) != c.problems {
			t.Errorf("%q: got %+v, %v", c.text, got, problems)
		}
		if got.listsHosts() != (c.version == 2) || got.isOld() != (c.version == 1) {
			t.Errorf("%q: lists hosts %v, old %v", c.text, got.listsHosts(), got.isOld())
		}
	}
}

func TestConfigDir(t *testing.T) {
	var c config
	if d := c.dir(target{"vm", "main"}); d != "" {
		t.Errorf("without a config %q", d)
	}
	c, _ = parseConfig("vm:work /work\nvm /vm\nbox:main /box\n")
	for in, want := range map[target]string{
		{"vm", "work"}:   "/work",
		{"vm", "main"}:   "/vm",
		{"box", "main"}:  "/box",
		{"box", "work"}:  "",
		{"x@vm", "main"}: "",
	} {
		if got := c.dir(in); got != want {
			t.Errorf("%v: got %q", in, got)
		}
	}
}

func TestConfigFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	if f := configFile(); f != home+"/.config/attach-picker/config" {
		t.Error(f)
	}
	if f := hostsFile(); f != home+"/.local/state/attach-picker/hosts" {
		t.Error(f)
	}
	t.Setenv("XDG_CONFIG_HOME", "/xdg")
	if f := configFile(); f != "/xdg/attach-picker/config" {
		t.Error(f)
	}
}

// The file is read again with every listing round, and an error is shown.
func TestLoadConfig(t *testing.T) {
	x := target{"vm", "x"}
	listed := func(m model) string {
		var hosts []string
		for _, h := range m.hosts {
			hosts = append(hosts, h.name)
		}
		return strings.Join(hosts, " ")
	}
	m := testModel("")
	m.config.path = filepath.Join(t.TempDir(), "config")
	m.memory = memory{filepath.Join(t.TempDir(), "hosts")}
	step := func(what, text string, msg any, hosts, dir, status string) {
		t.Helper()
		if text == "" {
			os.Remove(m.config.path)
		} else if err := os.WriteFile(m.config.path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		m.status = "" // as the key does that opens a session
		if msg == nil {
			m.Init()
		} else {
			m, _ = m.Update(msg)
		}
		if listed(m) != hosts || m.config.dir(x) != dir || m.status != status {
			t.Errorf("%s: hosts %q, directory %q, status %q", what, listed(m), m.config.dir(x), m.status)
		}
	}
	refresh := keyMsg("ctrl+r")
	step("no file", "", nil, "vm box down", "", "")
	step("version 1", "new /srv\nvm /one\n", refresh, "vm box down", "/one",
		"config version 1 is old: attach-picker --check-config updates it")
	step("version 2", "version 2\nnew\nvm /two\n", nil, "new vm", "/two", "")
	step("a wrong line", "version 2\nvm /two\nbox:x\n", refresh, "vm", "/two", "config line 3: no directory for box:x")
	step("changed during a session", "version 2\nbox\nvm /three\n", openedMsg{x, nil}, "box vm", "/three", "")
	step("no hosts", "version 2\n", refresh, "", "", "")
	step("back", "version 2\nbox\nvm\n", refresh, "box vm", "", "")
	step("too new", "version 3\nbox\n", refresh, "box vm", "",
		"config line 1: version 3 is newer than this attach-picker, which knows up to 2")
	step("removed", "", refresh, "box vm", "", "")

	// hosts given as arguments are kept, directories apply to them
	m = testModel("")
	m.config.path = filepath.Join(t.TempDir(), "config")
	m.given = true
	step("hosts given", "version 2\nnew\nvm /srv\n", nil, "vm box down", "/srv", "")
}

// Installed as "attach", the picker would run itself to list local.
func TestConfigLocalIsSelf(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Symlink(self, filepath.Join(dir, "attach")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	m := testModel("")
	m.config.path = filepath.Join(dir, "config")
	if err := os.WriteFile(m.config.path, []byte("version 2\nlocal\nvm\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.Init()
	if len(m.hosts) != 1 || m.hosts[0].name != "vm" || !strings.HasPrefix(m.status, "no local") {
		t.Errorf("hosts %v, status %q", m.hosts, m.status)
	}
}

// With a config file that lists hosts, another one can be opened, but isn't
// listed or remembered.
func TestOpenNotInConfig(t *testing.T) {
	dir := t.TempDir()
	m := testModel("new:x")
	m.width = 80
	m.config.path = filepath.Join(dir, "config")
	m.memory = memory{filepath.Join(dir, "hosts")}
	if err := os.WriteFile(m.config.path, []byte("version 2\nvm\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.Init()
	m, _ = m.Update(listedMsg{m.gen, "vm", nil, nil})
	m.open(false)
	if m.opening == nil || m.opening.String() != "new:x" || len(m.hosts) != 1 || m.memory.load() != nil {
		t.Fatalf("opening %v, hosts %v, remembered %v", m.opening, m.hosts, m.memory.load())
	}
	m, _ = m.Update(openedMsg{*m.opening, nil})
	if len(m.hosts) != 1 || !strings.Contains(m.hint(), "new is not listed: it isn't in the config file") {
		t.Errorf("hosts %v, hint %q", m.hosts, m.hint())
	}
	m, _ = m.Update(openedMsg{target{"vm", "x"}, nil})
	if m, _ = m.Update(keyMsg("ctrl+r")); m.status != "" {
		t.Errorf("status %q", m.status)
	}
}

// Where a new session starts: in the directory, if it can be entered.
func TestOpenInDirectory(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	odd := `it's $HOME "x" ` + "`x`"
	for _, d := range []string{"a b", odd, "closed"} {
		if err := os.Mkdir(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(home, "file"), nil, 0o644)
	os.Chmod(filepath.Join(home, "closed"), 0)
	defer os.Chmod(filepath.Join(home, "closed"), 0o755)

	for dir, want := range map[string]string{
		"":                "",
		"~":               "/",
		"~/":              "/",
		"~/a b":           "/a b",
		home + "/a b":     "/a b",
		"~/" + odd:        "/" + odd,
		home + "/" + odd:  "/" + odd,
		"~/missing":       "",
		home + "/missing": "",
		"~/file":          "",
	} {
		c := openCommand(target{"local", "x"}, dir, "/bin/sh")
		if want == "" && c.Dir != "" || want != "" && filepath.Clean(c.Dir) != filepath.Clean(home+want) {
			t.Errorf("local, %q: starts in %q", dir, c.Dir)
		}

		// what a shell there makes of it, started in the home as ssh does
		c = openCommand(target{"vm", "x"}, dir, "/bin/sh")
		sh := exec.Command("sh", "-c", `attach() { pwd; echo "$@"; }; SHELL=/bin/zsh; `+c.Args[len(c.Args)-1])
		sh.Dir = home
		out, err := sh.Output()
		if want := filepath.Clean(home+want) + "\n-- x /bin/zsh -l\n"; err != nil || string(out) != want {
			t.Errorf("vm, %q: got %q, %v", dir, out, err)
		}
	}
	if os.Getuid() != 0 { // root enters it anyway
		if c := openCommand(target{"local", "x"}, "~/closed", "/bin/sh"); c.Dir != "" {
			t.Errorf("starts in %q, which can't be entered", c.Dir)
		}
	}
}
