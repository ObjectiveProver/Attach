package main

import (
	"bufio"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// memory keeps the hosts sessions were opened on, so that every picker
// lists them, also those started later in other tabs, without any
// configuration. A config file that lists hosts takes its place. One ssh
// destination per line; lines may be deleted by hand to forget a host.
type memory struct {
	path string // "" remembers nothing
}

// hostsFile is $XDG_STATE_HOME/attach-picker/hosts, else
// ~/.local/state/attach-picker/hosts, on macOS too.
func hostsFile() string { return userFile("XDG_STATE_HOME", ".local/state", "hosts") }

// userFile is a file of the picker's in the folder the environment variable
// names, else in the given one in the user's home. "" if that isn't known.
func userFile(env, inHome, name string) string {
	dir := os.Getenv(env)
	if !filepath.IsAbs(dir) {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, inHome)
	}
	return filepath.Join(dir, "attach-picker", name)
}

// load returns the remembered hosts, in the order they were first
// opened. Lines that aren't host names (blank, comments, edits gone
// wrong) are skipped, as they would go to ssh.
func (r memory) load() []string {
	if r.path == "" {
		return nil
	}
	f, err := os.Open(r.path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var hosts []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		h := strings.TrimSpace(sc.Text())
		if isHostName(h) && !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	return hosts
}

// add remembers host, and tells if it wasn't yet. It appends, so pickers in
// other tabs adding at the same time don't lose each other's hosts.
func (r memory) add(host string) (added bool, err error) {
	if r.path == "" || slices.Contains(r.load(), host) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(r.path), 0o755); err != nil {
		return false, err
	}
	f, err := os.OpenFile(r.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return false, err
	}
	_, err = f.WriteString(host + "\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err == nil, err
}

// forget removes host.
func (r memory) forget(host string) error {
	if r.path == "" {
		return nil
	}
	hosts := r.load()
	if !slices.Contains(hosts, host) {
		return nil
	}
	hosts = slices.DeleteFunc(hosts, func(h string) bool { return h == host })
	var b strings.Builder
	for _, h := range hosts {
		b.WriteString(h + "\n")
	}
	return replaceFile(r.path, b.String())
}

// replaceFile writes a file at once, so that a picker reading it meanwhile
// sees either version. A link to a file elsewhere stays one.
func replaceFile(path, text string) error {
	if p, err := filepath.EvalSymlinks(path); err == nil {
		path = p
	}
	mode := os.FileMode(0o644)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(text)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
