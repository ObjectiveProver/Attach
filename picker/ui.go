package main

import (
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"
)

var (
	stPrompt   = style{color: magenta, bold: true}
	stCursor   = style{reverse: true}
	stBar      = style{color: blue}
	stSelected = style{color: blue, bold: true}
	stHost     = style{bold: true}
	stMatch    = style{color: green, bold: true}
	stAttached = style{color: cyan}
	stExited   = style{color: yellow}
	stFailed   = style{color: red}
	stDim      = style{dim: true}
	stKey      = style{bold: true}
	stWarn     = style{color: yellow}
)

// shown in place of an empty query
const placeholder = "filter, or type host:name, host or :name"

// the spinner, and how long each of its frames stays
var spinnerFrames = []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")

const spinnerDelay = time.Second / 12

type hostState int

const (
	hostLoading hostState = iota
	hostReady
	hostFailed
)

type hostEntry struct {
	name     string
	state    hostState
	err      string
	sessions []session
	// added by opening a session on it: kept only if it lists, so a
	// host that doesn't exist (a typo) isn't remembered
	unconfirmed bool
}

type rowKind int

const (
	rowHost    rowKind = iota // a host that runs attach
	rowSession                // one of its sessions
	rowInfo                   // a host still loading, or failed
)

type row struct {
	kind       rowKind
	host       int    // index into model.hosts
	sess       int    // index into its sessions, for rowSession
	key        string // what choosing it means: host or host:name
	match      []int  // matched byte offsets in key
	score      int
	selectable bool
}

// messages
type (
	listedMsg struct {
		gen      int
		host     string
		sessions []session
		err      error
	}
	spinMsg      struct{}
	checkDueMsg  struct{ query string }
	hostCheckMsg struct {
		query  string
		isHost bool
	}
	openedMsg struct {
		t   target
		err error
	}
)

type model struct {
	hosts   []hostEntry
	given   bool // hosts are from the arguments, not from the config file
	gen     int  // listing round, results of older ones are dropped
	session string
	shell   string
	check   hostCheck
	memory  memory // where hosts opened are remembered
	config  config // read again with every listing round

	input    line
	frame    int  // of the spinner
	spinning bool // a spinMsg is on its way

	rows   []row
	cursor int // index into rows, -1 when nothing is selectable
	offset int // first list row shown

	width, height int

	isHost   map[string]bool // cached host checks of queries
	checking map[string]bool
	waiting  string // query Enter was pressed on, until it is known what it opens
	exact    bool   // and it was Ctrl+o instead
	status   string // last error, cleared by the next key

	opening *target // session to open now, until it returns
	last    *target // the one opened before, which Ctrl+l goes back to
	lost    bool    // ssh to it failed, now or while it ran; until the next key
	offered bool    // the hint names Ctrl+l, as last may still be there
	quit    bool    // leave for the shell
}

func newModel(hosts []string, shell, session string) model {
	m := model{
		session:  session,
		shell:    shell,
		check:    newHostCheck(hosts),
		cursor:   -1,
		isHost:   map[string]bool{},
		checking: map[string]bool{},
	}
	m.setHosts(hosts)
	m.rebuild(false)
	return m
}

func (m *model) setHosts(hosts []string) {
	m.hosts = nil
	for _, h := range hosts {
		if m.hostIndex(h) < 0 { // not given twice
			m.hosts = append(m.hosts, hostEntry{name: h, state: hostLoading})
		}
	}
}

// Init returns what the picker starts with.
func (m *model) Init() []cmd {
	m.loadConfig()
	return append(m.fetch(), m.spin()...)
}

// listAll starts a new listing round.
func (m *model) listAll() []cmd {
	m.loadConfig()
	m.gen++
	for i := range m.hosts {
		m.hosts[i].state = hostLoading
	}
	m.rebuild(false)
	return append(m.fetch(), m.spin()...)
}

// loadConfig reads the config file. If it lists hosts those are the ones
// listed, unless some were given to this picker as arguments.
func (m *model) loadConfig() {
	err := m.config.load()
	if m.config.listsHosts() && !m.given {
		hosts := m.config.hosts
		if slices.Contains(hosts, "local") && isSelf() {
			hosts = slices.DeleteFunc(slices.Clone(hosts), func(h string) bool { return h == "local" })
			if err == nil {
				err = errors.New("no local, this is installed as 'attach': rename it to attach-picker")
			}
		}
		m.setHosts(hosts)
		m.rebuild(false)
	}
	if err != nil && m.status == "" {
		m.status = err.Error()
	}
}

// fetch asks all hosts at once; they fill in as they answer.
func (m model) fetch() []cmd {
	cmds := make([]cmd, len(m.hosts))
	for i, h := range m.hosts {
		gen, name := m.gen, h.name
		cmds[i] = func() any {
			s, err := listHost(name)
			return listedMsg{gen, name, s, err}
		}
	}
	return cmds
}

// spin keeps the spinner turning while a host hasn't answered. After that
// nothing happens in the picker until a key is pressed.
func (m *model) spin() []cmd {
	if m.spinning || !m.loading() {
		return nil
	}
	m.spinning = true
	return []cmd{after(spinnerDelay, spinMsg{})}
}

func (m model) spinner() string {
	return stDim.render(string(spinnerFrames[m.frame%len(spinnerFrames)]))
}

func (m model) loading() bool {
	for _, h := range m.hosts {
		if h.state == hostLoading {
			return true
		}
	}
	return false
}

// defaultHost is the first host, in the order given, that runs attach:
// :name goes there. It isn't known while one before it hasn't answered.
func (m model) defaultHost() (host string, known bool) {
	known = true
	for _, h := range m.hosts {
		switch h.state {
		case hostReady:
			return h.name, known
		case hostLoading:
			known = false
		}
	}
	return "", known
}

func (m model) query() string { return strings.TrimSpace(m.input.value()) }

// rebuild recomputes the rows from the hosts and the query. With
// reselect the best match gets selected, else the selection stays on the
// same entry if it is still there.
func (m *model) rebuild(reselect bool) {
	prev := m.selectedKey()
	q := m.query()

	// a row that can be selected if key matches the query
	matched := func(r row) row {
		if r.selectable = q == ""; !r.selectable {
			r.match, r.score, r.selectable = fuzzyMatch(q, r.key)
		}
		return r
	}

	m.rows = m.rows[:0]
	for hi, h := range m.hosts {
		switch h.state {
		case hostLoading:
			m.rows = append(m.rows, row{kind: rowInfo, host: hi})
			continue
		case hostFailed:
			if q == "" {
				m.rows = append(m.rows, row{kind: rowInfo, host: hi})
			}
			continue
		}
		head := matched(row{kind: rowHost, host: hi, key: h.name})
		var sessions []row
		for si, s := range h.sessions {
			if r := matched(row{kind: rowSession, host: hi, sess: si, key: h.name + ":" + s.Name}); r.selectable {
				sessions = append(sessions, r)
			}
		}
		// a host that doesn't match itself still heads its matching sessions
		if head.selectable || len(sessions) > 0 {
			m.rows = append(m.rows, head)
			m.rows = append(m.rows, sessions...)
		}
	}

	m.cursor = -1
	if !reselect && prev != "" {
		for i, r := range m.rows {
			if r.selectable && r.key == prev {
				m.cursor = i
			}
		}
	}
	if m.cursor < 0 {
		// the best match, the first of equals; without a query the first
		// entry
		for i, r := range m.rows {
			if r.selectable && (m.cursor < 0 || r.score > m.rows[m.cursor].score) {
				m.cursor = i
			}
		}
	}
	m.scrollToCursor()
}

func (m model) selectedKey() string {
	if m.cursor < 0 || m.cursor >= len(m.rows) {
		return ""
	}
	return m.rows[m.cursor].key
}

func (m *model) move(delta int) {
	if m.cursor < 0 {
		return
	}
	for i := m.cursor + delta; i >= 0 && i < len(m.rows); i += delta {
		if m.rows[i].selectable {
			m.cursor = i
			break
		}
	}
	m.scrollToCursor()
}

// moveBy moves by about n selectable rows, for page up and down.
func (m *model) moveBy(n int) {
	step := 1
	if n < 0 {
		step, n = -1, -n
	}
	for range n {
		m.move(step)
	}
}

func (m model) listHeight() int {
	// prompt, rule, blank line, hint, rule and help take six lines
	return max(1, m.height-6)
}

func (m *model) scrollToCursor() {
	h := m.listHeight()
	if m.cursor < 0 {
		m.offset = 0
		return
	}
	// keep the host heading in view with its first session
	top := m.cursor
	if r := m.rows[m.cursor]; r.kind == rowSession && r.sess == 0 && top > 0 {
		top--
	}
	if top < m.offset {
		m.offset = top
	}
	if m.cursor >= m.offset+h {
		m.offset = m.cursor - h + 1
	}
	m.offset = max(0, min(m.offset, len(m.rows)-h))
}

// pending is what has to answer before it's known what Enter opens.
type pending int

const (
	pendingNothing pending = iota
	pendingCheck           // the host check of the query
	pendingHosts           // hosts still loading
)

// target returns what Enter opens now, unless something is pending. With
// exact it's what Ctrl+o opens: the query as typed, whatever it matches.
func (m model) target(exact bool) (target, error, pending) {
	q, pick := m.query(), m.selectedKey()
	if exact {
		pick = ""
	}
	wait := pendingNothing
	isHost := false
	if needsHostCheck(q, pick) {
		known := false
		if isHost, known = m.isHost[q]; !known {
			wait = pendingCheck
		}
	}
	host, hostKnown := m.defaultHost()
	switch {
	case strings.HasPrefix(q, ":") && (pick == "" || q == ":"):
		if !hostKnown {
			wait = pendingHosts
		}
	case !exact && q != "" && pick == "" && !strings.Contains(q, ":") && m.hostIndex(q) < 0 && m.loading():
		// it may still match a session, rather than name a host
		wait = pendingHosts
	}
	t, err := choose(q, pick, isHost, host, m.session)
	return t, err, wait
}

// checkSoon schedules a host check of the query when the hint depends on
// it, once typing pauses.
func (m model) checkSoon() []cmd {
	q := m.query()
	if !needsHostCheck(q, m.selectedKey()) {
		return nil
	}
	if _, ok := m.isHost[q]; ok || m.checking[q] {
		return nil
	}
	return []cmd{after(150*time.Millisecond, checkDueMsg{q})}
}

func (m *model) checkNow(q string) []cmd {
	m.checking[q] = true
	c := m.check
	c.hosts = nil
	for _, h := range m.hosts {
		c.hosts = append(c.hosts, h.name)
	}
	return []cmd{func() any { return hostCheckMsg{q, c.isHost(q)} }}
}

// open opens what Enter (or with exact Ctrl+o) means now, or once that is
// known. (The methods that change the model are called before Update returns
// it: in "return m, m.open()" Go doesn't say which of the two is evaluated
// first.)
func (m *model) open(exact bool) []cmd {
	m.waiting = ""
	t, err, wait := m.target(exact)
	if wait != pendingNothing {
		q := m.query()
		m.waiting, m.exact = q, exact
		if wait == pendingHosts || m.checking[q] {
			return nil
		}
		return m.checkNow(q)
	}
	if errors.Is(err, errNothing) {
		return nil
	}
	if err != nil {
		m.status = err.Error()
		return nil
	}
	m.openTarget(t)
	return nil
}

func (m *model) openTarget(t target) {
	m.waiting = ""
	m.addHost(t.Host)
	m.opening = &t
}

// reopen goes back to the last session, whether it was detached from or its
// connection was lost. It doesn't wait for the host to be listed, but a
// session known to be gone isn't created again.
func (m *model) reopen() {
	if m.last == nil {
		return
	}
	if found, known := m.listed(*m.last); known && !found {
		m.status = m.last.String() + " has ended"
		return
	}
	m.openTarget(*m.last)
}

// listed tells whether t is among the sessions of its host, which isn't known
// unless the host is in the list and has answered.
func (m model) listed(t target) (found, known bool) {
	i := m.hostIndex(t.Host)
	if i < 0 || m.hosts[i].state != hostReady {
		return false, false
	}
	return slices.ContainsFunc(m.hosts[i].sessions, func(s session) bool { return s.Name == t.Name }), true
}

// addHost lists host, and remembers it for every picker, before a session
// is opened on it: pickers in new tabs list it while the session runs,
// and this one when it returns. The listing then decides if it stays.
// (How the session ended doesn't tell: ssh's 255 is also what a command
// there may end with.) With a config file that lists hosts, only that file
// adds one.
func (m *model) addHost(host string) {
	if m.hostIndex(host) >= 0 || m.config.listsHosts() {
		return
	}
	added, err := m.memory.add(host)
	if err != nil {
		m.status = "can't remember " + host + ": " + err.Error()
	}
	// listed by the next round, when the session returns; one another
	// picker added since this one started was confirmed there
	m.hosts = append(m.hosts, hostEntry{name: host, state: hostLoading, unconfirmed: added})
}

func (m model) hostIndex(host string) int {
	return slices.IndexFunc(m.hosts, func(h hostEntry) bool { return h.name == host })
}

// Update returns the model after a message, and what to do next.
func (m model) Update(msg any) (model, []cmd) {
	switch msg := msg.(type) {
	case sizeMsg:
		m.width, m.height = msg.w, msg.h
		m.scrollToCursor()
		return m, nil

	case listedMsg:
		i := m.hostIndex(msg.host)
		if msg.gen != m.gen || i < 0 {
			return m, nil
		}
		h := &m.hosts[i]
		switch {
		case msg.err != nil && h.unconfirmed:
			// opened once, never reached: not kept
			m.hosts = slices.Delete(m.hosts, i, i+1)
			m.memory.forget(msg.host)
			if m.status == "" {
				m.status = fmt.Sprintf("%s: %v, not kept in the list", msg.host, msg.err)
			}
		case msg.err != nil:
			h.state, h.err, h.sessions = hostFailed, msg.err.Error(), nil
		default:
			h.state, h.err, h.sessions = hostReady, "", msg.sessions
			h.unconfirmed = false
		}
		if m.last != nil && m.last.Host == msg.host {
			found, known := m.listed(*m.last)
			m.offered = found || !known
		}
		m.rebuild(false)
		if m.waiting != "" {
			cmds := m.open(m.exact)
			return m, cmds
		}
		return m, m.checkSoon()

	case spinMsg:
		m.spinning = false
		m.frame++
		cmds := m.spin()
		return m, cmds

	case checkDueMsg:
		if msg.query != m.query() {
			return m, nil
		}
		if _, ok := m.isHost[msg.query]; ok || m.checking[msg.query] {
			return m, nil
		}
		cmds := m.checkNow(msg.query)
		return m, cmds

	case hostCheckMsg:
		delete(m.checking, msg.query)
		m.isHost[msg.query] = msg.isHost
		if m.waiting != "" && msg.query == m.waiting {
			cmds := m.open(m.exact)
			return m, cmds
		}
		return m, nil

	case openedMsg:
		m.opening, m.last = nil, &msg.t
		var ee *exec.ExitError
		exited := errors.As(msg.err, &ee)
		m.lost = exited && msg.t.Host != "local" && ee.ExitCode() == 255
		if msg.err != nil && !exited {
			m.status = msg.err.Error()
		}
		// back from a session: a fresh list, as hosts and sessions change
		m.input.set("")
		m.isHost = map[string]bool{}
		cmds := m.listAll()
		// after detaching the host's answer decides, if it is asked: a
		// session that has ended returns in the same way
		m.offered = m.lost || m.hostIndex(msg.t.Host) < 0
		if m.status == "" && !m.lost && m.config.listsHosts() && m.hostIndex(msg.t.Host) < 0 && !slices.Contains(m.config.hosts, msg.t.Host) {
			m.status = msg.t.Host + " is not listed: it isn't in the config file"
		}
		return m, cmds

	case textMsg:
		m.input.insert(string(msg))
		return m.edited()

	case keyMsg:
		m.status, m.lost = "", false
		if msg != "enter" && msg != "ctrl+o" {
			m.waiting = "" // any other key takes Enter back
		}
		switch msg {
		case "esc", "ctrl+c", "ctrl+g", "ctrl+q":
			m.quit = true
			return m, nil
		case "enter":
			cmds := m.open(false)
			return m, cmds
		case "ctrl+o":
			cmds := m.open(true)
			return m, cmds
		case "ctrl+l":
			m.reopen()
			return m, nil
		case "up", "ctrl+p":
			m.move(-1)
			return m, m.checkSoon()
		case "down", "ctrl+n":
			m.move(1)
			return m, m.checkSoon()
		case "pgup":
			m.moveBy(-m.listHeight())
			return m, m.checkSoon()
		case "pgdown":
			m.moveBy(m.listHeight())
			return m, m.checkSoon()
		case "tab":
			// takes the selected entry into the query, to edit it
			if k := m.selectedKey(); k != "" {
				if !strings.Contains(k, ":") {
					k += ":"
				}
				m.input.set(k)
				m.rebuild(true)
			}
			return m, nil
		case "ctrl+r":
			m.isHost = map[string]bool{}
			cmds := m.listAll()
			return m, cmds
		}
		before := m.input.value()
		m.input.key(msg)
		if m.input.value() != before {
			return m.edited()
		}
	}
	return m, nil
}

// edited filters the list again after a change of the query.
func (m model) edited() (model, []cmd) {
	m.status, m.waiting, m.lost = "", "", false
	m.rebuild(true)
	return m, m.checkSoon()
}

// View returns the lines of the screen.
func (m model) View() []string {
	w := m.width
	rule := stDim.render(" " + strings.Repeat("─", max(0, w-2)))

	// prompt line, with the count of matches on the right
	count := ""
	if q := m.query(); q != "" {
		n, total := 0, 0
		for _, r := range m.rows {
			if r.selectable {
				n++
			}
		}
		for _, h := range m.hosts {
			if h.state == hostReady {
				total += 1 + len(h.sessions)
			}
		}
		count = fmt.Sprintf("%d/%d", n, total)
	}
	input := m.input.view(max(10, w-11))
	if len(m.input.text) == 0 {
		input = stCursor.render(placeholder[:1]) + stDim.render(placeholder[1:])
	}
	lines := []string{
		spread(" "+stPrompt.render("❯")+" "+input, stDim.render(count)+" ", w),
		rule,
	}

	end := len(lines) + m.listHeight()
	if len(m.hosts) == 0 {
		lines = append(lines, stDim.render(" no hosts yet: type host:name, its host is then listed"))
	} else if len(m.rows) == 0 && m.query() != "" {
		lines = append(lines, stDim.render(" no match"))
	}
	for i := m.offset; i < len(m.rows) && len(lines) < end; i++ {
		lines = append(lines, m.renderRow(i, w))
	}
	for len(lines) < end {
		lines = append(lines, "")
	}
	return append(lines, "", truncate(m.hint(), w), rule, truncate(keyHelp(), w))
}

// keyHelp is the line of keys at the bottom (Ctrl+o and Ctrl+l are only in the
// hint, when there is something they open, as all wouldn't fit in 80 columns): keys
// bold, what they do dimmed. Bold and faint cancel out in many terminals, so the keys
// aren't dimmed.
func keyHelp() string {
	keys := [][2]string{
		{"Enter", "Attach or create session"},
		{"Tab", "Autocomplete"},
		{"Ctrl+r", "Refresh"},
		{"Esc", "Skip"},
	}
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = stKey.render(k[0]) + stDim.render(" "+k[1])
	}
	return " " + strings.Join(parts, stDim.render(" · "))
}

// hint says what Enter does, or what went wrong, and that Ctrl+l goes back to
// the last session. That stays while something is typed: if both don't fit,
// the session isn't named, and then the first part is cut.
func (m model) hint() string {
	s := m.enterHint()
	if !m.offered {
		return s
	}
	offer := " "
	if s != "" {
		offer = stDim.render(" · ")
	}
	offer += stKey.render("Ctrl+l") + stDim.render(" Reconnect")
	named := m.lost && m.status == "" // by the first part
	if to := stDim.render(" to " + m.last.String()); !named && textWidth(s+offer+to) <= m.width {
		offer += to
	}
	return truncate(s, max(0, m.width-textWidth(offer))) + offer
}

// enterHint says what Enter does, or why it can't.
func (m model) enterHint() string {
	if m.status != "" {
		return " " + stFailed.render(m.status)
	}
	if m.lost && m.offered {
		// ssh doesn't tell if there was a connection before
		return " " + stWarn.render("no connection to "+m.last.String())
	}
	if m.waiting != "" {
		return " " + stDim.render("looking up "+m.waiting+"…")
	}
	t, err, wait := m.target(false)
	if errors.Is(err, errNothing) || wait == pendingHosts {
		if m.loading() {
			return " " + m.spinner() + stDim.render(" asking hosts")
		}
		return ""
	}
	if err != nil {
		return " " + stWarn.render(err.Error())
	}
	s := " " + stPrompt.render("→") + " " + stHost.render(t.Host) + ":" + t.Name
	if found, known := m.listed(t); known && !found {
		s += stDim.render(" (new session)")
	}
	// a session typed in full, but with a name that matches another
	if x, err, _ := m.target(true); err == nil && x != t && strings.Contains(m.query(), ":") {
		s += stDim.render(" · ") + stKey.render("Ctrl+o") + stDim.render(" "+x.String())
	}
	return s
}

func (m model) renderRow(i, w int) string {
	r := m.rows[i]
	h := m.hosts[r.host]
	sel := i == m.cursor

	bar := "  "
	if sel {
		bar = stBar.render("▌") + " "
	}
	name := func(text string, from int, base style) string {
		// text is key[from:]; matched characters are highlighted
		var b strings.Builder
		hl := map[int]bool{}
		for _, o := range r.match {
			hl[o-from] = true
		}
		for j, c := range text {
			st := base
			if hl[j] {
				st = stMatch
			}
			b.WriteString(st.render(string(c)))
		}
		return b.String()
	}

	switch r.kind {
	case rowInfo:
		var right string
		if h.state == hostLoading {
			right = m.spinner()
		} else {
			right = stFailed.dimmed().render(h.err)
		}
		return spread(bar+stDim.render(h.name), right+" ", w)

	case rowHost:
		base := stHost
		if sel {
			base = stSelected
		} else if !r.selectable {
			base = stHost.dimmed()
		}
		right := ""
		if len(h.sessions) == 0 {
			right = stDim.render("no sessions")
		}
		return spread(bar+name(h.name, 0, base), right+" ", w)

	default:
		s := h.sessions[r.sess]
		base := style{}
		if sel {
			base = stSelected
		}
		var meta []string
		if s.Attached {
			meta = append(meta, stAttached.render("attached"))
		}
		if s.Exited {
			meta = append(meta, stExited.render("exited"))
		}
		if s.Stuck {
			meta = append(meta, stFailed.render("not answering"))
		}
		if t := shortTime(s.Started); t != "" {
			meta = append(meta, stDim.render(t))
		}
		return spread(bar+"  "+name(s.Name, len(h.name)+1, base), strings.Join(meta, "  ")+" ", w)
	}
}

// shortTime turns "2026-12-19 18:01:32", a time on the session's host,
// into "Dec 19 18:01", with the year if it isn't this one.
func shortTime(s string) string {
	t, err := time.Parse(time.DateTime, s)
	if err != nil {
		return s
	}
	if t.Year() != time.Now().Year() {
		return t.Format("Jan _2 2006")
	}
	return t.Format("Jan _2 15:04")
}
