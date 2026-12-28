package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// configVersion is the version of the config file's format that this picker
// writes. Files without a version line are version 1: it only had
// directories, which every line needed. Since 2 the hosts are the ones listed.
const configVersion = 2

// config is what is set by hand: the hosts to list, and the directories new
// sessions start in. Besides the version, each line has a host, or host:name
// for one of its sessions, then a directory there:
//
//	version 2
//	box
//	vm          ~/projects
//	vm:attach   ~/projects/attach
//
// Blank lines and those starting with "#" are skipped. Only checkConfig
// writes to the file, after asking.
type config struct {
	path    string   // "" has no settings
	version int      // 0 without a file, or with one that can't be used
	hosts   []string // in the order of the file
	dirs    map[string]string
}

// configFile is $XDG_CONFIG_HOME/attach-picker/config, else
// ~/.config/attach-picker/config, on macOS too.
func configFile() string { return userFile("XDG_CONFIG_HOME", ".config", "config") }

// listsHosts tells whether the hosts listed are those of the file, and no
// others.
func (c config) listsHosts() bool { return c.version >= 2 }

// load reads the file again. Without one there are no settings.
func (c *config) load() error {
	path := c.path
	*c = config{path: path}
	if path == "" {
		return nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var problems []error
	*c, problems = parseConfig(string(b))
	c.path = path
	switch {
	case c.isOld():
		return fmt.Errorf("config version %d is old: attach-picker %s updates it", c.version, checkOption)
	case len(problems) > 0:
		return fmt.Errorf("config %w", problems[0])
	}
	return nil
}

func (c config) isOld() bool { return c.version > 0 && c.version < configVersion }

// parseConfig returns the settings, and what is wrong with the file. Lines
// that are wrong are left out.
func parseConfig(text string) (config, []error) {
	c := config{version: 1, dirs: map[string]string{}}
	lines := strings.Split(text, "\n")
	version := slices.IndexFunc(lines, isVersion)
	if version >= 0 {
		_, value := setting(lines[version])
		var err error
		if c.version, err = strconv.Atoi(value); err != nil || c.version < 1 {
			err = fmt.Errorf("'%s' is not a version", value)
		} else if c.version > configVersion {
			err = fmt.Errorf("version %d is newer than this attach-picker, which knows up to %d", c.version, configVersion)
		}
		if err != nil {
			// what the rest means isn't known
			return config{}, []error{fmt.Errorf("line %d: %w", version+1, err)}
		}
	}
	var problems []error
	seen := map[string]bool{}
	for i, l := range lines {
		key, value := setting(l)
		if key == "" || i == version {
			continue
		}
		var err error
		if seen[key] || isVersion(l) {
			err = fmt.Errorf("%s is already set above", key)
		} else {
			seen[key] = true
			err = c.set(key, value)
		}
		if err != nil {
			problems = append(problems, fmt.Errorf("line %d: %w", i+1, err))
		}
	}
	return c, problems
}

// setting splits a line. The value is the rest of it, it may have spaces.
// Lines without a setting have no key.
func setting(l string) (key, value string) {
	l = strings.TrimSpace(l)
	if strings.HasPrefix(l, "#") {
		return "", ""
	}
	if sp := strings.IndexFunc(l, unicode.IsSpace); sp >= 0 {
		return l[:sp], strings.TrimSpace(l[sp:])
	}
	return l, ""
}

func isDir(value string) bool {
	return value == "~" || strings.HasPrefix(value, "~/") || strings.HasPrefix(value, "/")
}

// isVersion tells the line with the version from one for a host of that name.
func isVersion(l string) bool {
	key, value := setting(l)
	return key == "version" && value != "" && !isDir(value)
}

func (c *config) set(key, dir string) error {
	host, name, named := strings.Cut(key, ":")
	switch {
	case !isHostName(host) || named && name == "":
		return fmt.Errorf("'%s' is not a host or host:session", key)
	case dir == "" && (named || !c.listsHosts()):
		return fmt.Errorf("no directory for %s", key)
	case dir != "" && !isDir(dir):
		// a relative one would depend on where the picker was started
		// for local, and on CDPATH elsewhere
		return errors.New("a directory starts with / or ~/")
	}
	if dir != "" {
		c.dirs[key] = dir
	}
	if !slices.Contains(c.hosts, host) {
		c.hosts = append(c.hosts, host)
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
