package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// checkOption is the argument that checks the config file instead of showing
// the list. No host starts with "-".
const checkOption = "--check-config"

const configIntro = `# The hosts attach-picker lists, in this order. A directory after a host is
# where new sessions start there, one after host:session is for that session:
#
#   my-server
#   my-server        ~/projects
#   my-server:work   /srv/work
`

// checkConfig says what is wrong with the config file. If there is none, or
// one of an older version, it shows what it would be with hosts, the ones
// listed so far, and writes that if confirm (nil: nobody to ask) agrees.
// Returns the exit status: 0 if the file is then up to date and right.
func checkConfig(path string, hosts []string, out io.Writer, confirm func(question string) bool) int {
	if path == "" {
		fmt.Fprintln(out, "no home directory to look for the config file in")
		return 1
	}
	b, err := os.ReadFile(path)
	missing := errors.Is(err, fs.ErrNotExist)
	if err != nil && !missing {
		fmt.Fprintln(out, err)
		return 1
	}
	c, problems := parseConfig(string(b))
	updated := true
	if missing || c.isOld() {
		next := updateConfig(string(b), hosts)
		question := "Create it?"
		if missing {
			fmt.Fprintf(out, "%s doesn't exist.\n", path)
		} else {
			fmt.Fprintf(out, "%s is version %d, the current one is %d.\n", path, c.version, configVersion)
			question = "Update it?"
		}
		fmt.Fprintf(out, "With the hosts listed so far it would be:\n\n")
		for _, l := range strings.Split(strings.TrimSuffix(next, "\n"), "\n") {
			fmt.Fprintln(out, strings.TrimRight("  "+l, " \r"))
		}
		fmt.Fprintln(out)
		if confirm == nil {
			fmt.Fprintf(out, "Nothing written. Run in a terminal, attach-picker %s offers to do it.\n", checkOption)
			updated = false
		} else if !confirm(question) {
			fmt.Fprintln(out, "Nothing written.")
			updated = false
		} else if err := writeConfig(path, string(b), next); err != nil {
			fmt.Fprintln(out, "Nothing written:", err)
			updated = false
		} else {
			c, problems = parseConfig(next)
		}
	}
	switch {
	case len(problems) > 0:
		what := "has lines that are skipped"
		if c.version == 0 {
			what = "can't be used"
		}
		fmt.Fprintf(out, "%s %s:\n", path, what)
		for _, p := range problems {
			fmt.Fprintf(out, "  %v\n", p)
		}
		return 1
	case !updated:
		return 1
	case len(c.hosts) == 0:
		fmt.Fprintf(out, "%s is right (version %d), but has no hosts.\n", path, c.version)
	default:
		fmt.Fprintf(out, "%s is right (version %d). Hosts: %s\n", path, c.version, strings.Join(c.hosts, ", "))
	}
	return 0
}

// updateConfig returns text in the current version, with the hosts it
// doesn't have yet at the end. The lines it has, comments too, stay.
func updateConfig(text string, hosts []string) string {
	lines := strings.Split(strings.TrimRight(text, " \t\r\n"), "\n")
	if v := slices.IndexFunc(lines, isVersion); v >= 0 {
		lines = slices.Delete(lines, v, v+1)
	}
	body := strings.Trim(strings.Join(lines, "\n"), "\r\n")
	if body == "" {
		body = configIntro
	}
	text = fmt.Sprintf("version %d\n\n%s\n", configVersion, body)
	c, _ := parseConfig(text)
	for _, h := range hosts {
		if isHostName(h) && !slices.Contains(c.hosts, h) {
			c.hosts = append(c.hosts, h)
			text += h + "\n"
		}
	}
	return text
}

// writeConfig replaces the file, which had the given text ("" for none)
// when it was shown.
func writeConfig(path, was, text string) error {
	if b, err := os.ReadFile(path); err == nil && string(b) != was || err != nil && was != "" {
		return errors.New("the file was changed meanwhile")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return replaceFile(path, text)
}

// askYesNo asks in the terminal. Enter alone is a yes, the end of the input
// isn't.
func askYesNo(question string) bool {
	fmt.Print(question + " [Y/n] ")
	answer, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		fmt.Println()
		return false
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "" || answer == "y" || answer == "yes"
}
