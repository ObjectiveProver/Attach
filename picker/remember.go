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
// configuration. One ssh destination per line; lines may be deleted by
// hand to forget a host.
type memory struct {
	path string // "" remembers nothing
}

// hostsFile is $XDG_STATE_HOME/attach-picker/hosts, else
// ~/.local/state/attach-picker/hosts, on macOS too.
func hostsFile() string {
	dir := os.Getenv("XDG_STATE_HOME")
	if !filepath.IsAbs(dir) {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "attach-picker", "hosts")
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
		if !strings.HasPrefix(h, "-") && validHost.MatchString(h) && !slices.Contains(hosts, h) {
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

// forget removes host, replacing the file at once so that a picker
// reading it meanwhile sees either version.
func (r memory) forget(host string) error {
	if r.path == "" {
		return nil
	}
	hosts := r.load()
	if !slices.Contains(hosts, host) {
		return nil
	}
	hosts = slices.DeleteFunc(hosts, func(h string) bool { return h == host })
	tmp, err := os.CreateTemp(filepath.Dir(r.path), ".hosts-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	var b strings.Builder
	for _, h := range hosts {
		b.WriteString(h + "\n")
	}
	_, err = tmp.WriteString(b.String())
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), r.path)
}
