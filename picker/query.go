package main

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var (
	validName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	validHost = regexp.MustCompile(`^[A-Za-z0-9._@-]+$`)
)

// isHostName tells whether h can go to ssh as a destination, not an option.
func isHostName(h string) bool { return !strings.HasPrefix(h, "-") && validHost.MatchString(h) }

// errNothing means Enter was pressed with nothing typed or highlighted.
var errNothing = errors.New("nothing to open")

// target is the session Enter opens.
type target struct {
	Host string
	Name string
}

func (t target) String() string { return t.Host + ":" + t.Name }

// needsHostCheck reports whether choosing between query and the
// highlighted pick depends on whether query names a host.
func needsHostCheck(query, pick string) bool {
	return query != "" && pick != "" && !strings.Contains(query, ":")
}

// choose returns what Enter opens, given the typed query, the highlighted
// entry (host or host:name, "" for none), whether query names a host
// (only used when needsHostCheck says so), the first host that runs
// attach ("" for none) and the session opened for a bare host.
//
// A host typed in full, or anything ending in ":", wins over a fuzzy
// match: "claude:" opens claude:main, not a "main:claude" session. With
// no match the query names the session.
func choose(query, pick string, queryIsHost bool, defaultHost, session string) (target, error) {
	typed := pick == ""
	switch {
	case strings.HasSuffix(query, ":"):
		typed = true
	case strings.Contains(query, ":"):
	case queryIsHost:
		typed = true
	}
	if typed {
		pick = query
	}
	if pick == "" {
		return target{}, errNothing
	}
	host, name, _ := strings.Cut(pick, ":")
	if name == "" {
		name = session
	}
	// one that exists may have any name attach takes
	if typed && !validName.MatchString(name) {
		return target{}, errors.New("use letters, digits, '.', '_' and '-' in session names")
	}
	if host == "" {
		if defaultHost == "" {
			return target{}, fmt.Errorf("no host runs attach, type host:%s", name)
		}
		host = defaultHost
	}
	if !isHostName(host) {
		return target{}, fmt.Errorf("'%s' is not a host name", host)
	}
	return target{host, name}, nil
}
