package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseConfig(t *testing.T) {
	for _, c := range []struct{ line, key, dir, err string }{
		{"vm ~/projects", "vm", "~/projects", ""},
		{"  user@vm.lan:work \t /srv/my app \r", "user@vm.lan:work", "/srv/my app", ""},
		{"local ~", "local", "~", ""},
		{"vm /srv/a#b", "vm", "/srv/a#b", ""},
		{"", "", "", ""},
		{"  # vm ~/projects", "", "", ""},
		{"vm", "", "", "no directory for vm"},
		{"vm projects", "", "", "a directory starts with / or ~/"},
		{"vm ~other/projects", "", "", "a directory starts with / or ~/"},
		{"vm '/srv'", "", "", "a directory starts with / or ~/"},
		{"vm: /srv", "", "", "'vm:' is not a host or host:name"},
		{":work /srv", "", "", "':work' is not a host or host:name"},
		{"-oProxyCommand=x /srv", "", "", "'-oProxyCommand=x' is not a host or host:name"},
	} {
		dirs, err := parseConfig("box /box\n" + c.line + "\nlast /last")
		want := map[string]string{"box": "/box", "last": "/last"}
		if c.key != "" {
			want[c.key] = c.dir
		}
		if fmt.Sprint(dirs) != fmt.Sprint(want) {
			t.Errorf("%q: got %q", c.line, dirs)
		}
		if c.err != "" {
			c.err = "config line 2: " + c.err
		}
		if got := fmt.Sprint(err); got != c.err && (err != nil || c.err != "") {
			t.Errorf("%q: error %q", c.line, got)
		}
	}
	// the first of several
	if _, err := parseConfig("vm\n\nbox\n"); err == nil || !strings.Contains(err.Error(), "line 1:") {
		t.Errorf("error %v", err)
	}
}

func TestConfigDir(t *testing.T) {
	var c config
	if d := c.dir(target{"vm", "main"}); d != "" {
		t.Errorf("without a config %q", d)
	}
	c.dirs, _ = parseConfig("vm:work /work\nvm /vm\nbox:main /box\n")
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
	write := func(m model, text string) {
		if err := os.WriteFile(m.config.path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m := testModel("")
	m.config.path = filepath.Join(t.TempDir(), "config")
	m.Init()
	if m.status != "" || m.config.dir(target{"vm", "x"}) != "" {
		t.Errorf("without the file: %q, %v", m.status, m.config.dirs)
	}
	write(m, "vm /one\nbox\n")
	m, _ = m.Update(keyMsg("ctrl+r"))
	if !strings.Contains(m.hint(), "config line 2: no directory for box") || m.config.dir(target{"vm", "x"}) != "/one" {
		t.Errorf("hint %q, %v", m.hint(), m.config.dirs)
	}
	write(m, "vm /two\n")
	m, _ = m.Update(openedMsg{target{"vm", "x"}, nil})
	if m.config.dir(target{"vm", "x"}) != "/two" {
		t.Errorf("after a session: %v", m.config.dirs)
	}
	os.Remove(m.config.path)
	m, _ = m.Update(keyMsg("ctrl+r"))
	if m.status != "" || m.config.dir(target{"vm", "x"}) != "" {
		t.Errorf("file removed: %q, %v", m.status, m.config.dirs)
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
