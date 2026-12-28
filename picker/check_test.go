package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpdateConfig(t *testing.T) {
	hosts := []string{"vm", "me@box.lan", "-x", "vm", "a b"}
	for _, c := range []struct{ name, text, want string }{
		{"no file", "", "version 2\n\n" + configIntro + "\nvm\nme@box.lan\n"},
		{"empty", " \n\r\n", "version 2\n\n" + configIntro + "\nvm\nme@box.lan\n"},
		{"without a version", "# mine\n\nvm:a  ~/a\nnew /srv/my app\n",
			"version 2\n\n# mine\n\nvm:a  ~/a\nnew /srv/my app\nme@box.lan\n"},
		{"with one, no newline at the end", "# mine\nversion 1\nvm /srv",
			"version 2\n\n# mine\nvm /srv\nme@box.lan\n"},
		// it stays, to be put right by hand
		{"wrong lines", "vm\nbox srv\n", "version 2\n\nvm\nbox srv\nme@box.lan\n"},
	} {
		if got := updateConfig(c.text, hosts); got != c.want {
			t.Errorf("%s: got\n%s", c.name, got)
		}
	}
	if c, problems := parseConfig(updateConfig("", nil)); c.version != configVersion || c.hosts != nil || problems != nil {
		t.Errorf("no hosts: %+v, %v", c, problems)
	}
}

func TestCheckConfig(t *testing.T) {
	yes := func(string) bool { return true }
	no := func(string) bool { return false }
	const v1 = "vm ~/projects\n"
	const v2 = "version 2\n\nvm ~/projects\nbox\n"
	for _, c := range []struct {
		name, text string // "" for no file
		confirm    func(string) bool
		status     int
		says       []string
		after      string
	}{
		{"right", v2, no, 0, []string{"is right (version 2). Hosts: vm, box\n"}, v2},
		{"without hosts", "version 2\n", no, 0, []string{"has no hosts"}, "version 2\n"},
		{"wrong lines", "version 2\nvm:x\nbox srv\n", yes, 1,
			[]string{"has lines that are skipped:\n  line 2: no directory for vm:x\n  line 3: a directory starts with / or ~/\n"},
			"version 2\nvm:x\nbox srv\n"},
		{"too new", "version 3\nvm\n", yes, 1, []string{"can't be used:\n  line 1: version 3 is newer"}, "version 3\nvm\n"},
		{"created", "", yes, 0, []string{"doesn't exist", "\n  vm\n  box\n", "Hosts: vm, box\n"}, updateConfig("", []string{"vm", "box"})},
		{"not created", "", no, 1, []string{"doesn't exist", "Nothing written"}, ""},
		{"not created, nobody to ask", "", nil, 1, []string{"doesn't exist", "Run in a terminal"}, ""},
		{"updated", v1, yes, 0, []string{"is version 1, the current one is 2", "\n  version 2\n\n  vm ~/projects\n  box\n", "Hosts: vm, box\n"}, v2},
		{"not updated", v1, no, 1, []string{"Nothing written"}, v1},
		{"not updated, nobody to ask", v1, nil, 1, []string{"Run in a terminal"}, v1},
		{"updated, still wrong", v1 + "vm:x\n", yes, 1, []string{"line 4: no directory for vm:x"}, "version 2\n\n" + v1 + "vm:x\nbox\n"},
		{"not updated, and wrong", v1 + "vm:x\n", no, 1, []string{"line 2: no directory for vm:x"}, v1 + "vm:x\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "attach-picker", "config")
			if c.text != "" {
				os.Mkdir(filepath.Dir(path), 0o755)
				if err := os.WriteFile(path, []byte(c.text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var out strings.Builder
			if status := checkConfig(path, []string{"vm", "box"}, &out, c.confirm); status != c.status {
				t.Errorf("status %d", status)
			}
			for _, s := range c.says {
				if !strings.Contains(out.String(), s) {
					t.Errorf("doesn't say %q:\n%s", s, out.String())
				}
			}
			if b, _ := os.ReadFile(path); string(b) != c.after {
				t.Errorf("file is now\n%s", b)
			}
			if st, err := os.Stat(path); err == nil && c.text != "" && st.Mode().Perm() != 0o600 {
				t.Errorf("mode %v", st.Mode())
			}
			// once written there is nothing more to do
			if c.status == 0 && checkConfig(path, nil, &out, nil) != 0 {
				t.Errorf("second time:\n%s", out.String())
			}
		})
	}
}

// The file may be a link, as into a folder kept in git, and it may be edited
// while the question is open.
func TestCheckConfigFile(t *testing.T) {
	dir := t.TempDir()
	real, link := filepath.Join(dir, "real"), filepath.Join(dir, "link")
	os.WriteFile(real, []byte("vm /srv\n"), 0o644)
	if err := os.Symlink("real", link); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	edit := func(string) bool {
		os.WriteFile(real, []byte("box /srv\n"), 0o644)
		return true
	}
	if status := checkConfig(link, nil, &out, edit); status != 1 || !strings.Contains(out.String(), "changed meanwhile") {
		t.Errorf("status %d:\n%s", status, out.String())
	}
	if b, _ := os.ReadFile(real); string(b) != "box /srv\n" {
		t.Errorf("file is now\n%s", b)
	}
	if status := checkConfig(link, nil, &out, func(string) bool { return true }); status != 0 {
		t.Errorf("status %d:\n%s", status, out.String())
	}
	if l, _ := os.Readlink(link); l != "real" {
		t.Error("no longer a link")
	}
	if b, _ := os.ReadFile(real); string(b) != "version 2\n\nbox /srv\n" {
		t.Errorf("file is now\n%s", b)
	}
	if files, _ := os.ReadDir(dir); len(files) != 2 {
		t.Errorf("left behind: %v", files)
	}
	if status := checkConfig(dir, nil, &out, nil); status != 1 {
		t.Errorf("a folder: status %d", status)
	}
}
