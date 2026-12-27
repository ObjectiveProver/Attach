package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"unicode"
)

// config is what is set by hand, in a file the picker only reads: the
// directories new sessions start in. Each line has a host, or host:name for
// one session, then a directory there:
//
//	vm          ~/projects
//	vm:attach   ~/projects/attach
//
// Blank lines and those starting with "#" are skipped.
type config struct {
	path string // "" has no settings
	dirs map[string]string
}

// configFile is $XDG_CONFIG_HOME/attach-picker/config, else
// ~/.config/attach-picker/config, on macOS too.
func configFile() string { return userFile("XDG_CONFIG_HOME", ".config", "config") }

// load reads the file again. Without one there are no settings.
func (c *config) load() error {
	c.dirs = nil
	if c.path == "" {
		return nil
	}
	b, err := os.ReadFile(c.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	c.dirs, err = parseConfig(string(b))
	return err
}

// parseConfig returns the directories by host or host:name. Lines that are
// wrong are left out, and the error is about the first of them.
func parseConfig(text string) (map[string]string, error) {
	dirs := map[string]string{}
	var first error
	for i, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		// the directory is the rest of the line, it may have spaces
		key, dir := l, ""
		if sp := strings.IndexFunc(l, unicode.IsSpace); sp >= 0 {
			key, dir = l[:sp], strings.TrimSpace(l[sp:])
		}
		if err := checkSetting(key, dir); err != nil {
			if first == nil {
				first = fmt.Errorf("config line %d: %w", i+1, err)
			}
			continue
		}
		dirs[key] = dir
	}
	return dirs, first
}

func checkSetting(key, dir string) error {
	host, name, named := strings.Cut(key, ":")
	switch {
	case strings.HasPrefix(host, "-") || !validHost.MatchString(host) || named && name == "":
		return fmt.Errorf("'%s' is not a host or host:name", key)
	case dir == "":
		return fmt.Errorf("no directory for %s", key)
	case dir != "~" && !strings.HasPrefix(dir, "~/") && !strings.HasPrefix(dir, "/"):
		// a relative one would depend on where the picker was started
		// for local, and on CDPATH elsewhere
		return errors.New("a directory starts with / or ~/")
	}
	return nil
}

// dir returns the directory t starts in if it's new, "" for the usual one.
func (c config) dir(t target) string {
	if d, ok := c.dirs[t.String()]; ok {
		return d
	}
	return c.dirs[t.Host]
}
