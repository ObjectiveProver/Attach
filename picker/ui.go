package main

import (
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/sahilm/fuzzy"
)

// Only the terminal's 16 theme colors, its default foreground and
// background, and text attributes are used, so the picker follows the
// terminal theme and its changes.
var (
	stPrompt   = lipgloss.NewStyle().Foreground(lipgloss.Magenta).Bold(true)
	stBar      = lipgloss.NewStyle().Foreground(lipgloss.Blue)
	stSelected = lipgloss.NewStyle().Foreground(lipgloss.Blue).Bold(true)
	stHost     = lipgloss.NewStyle().Bold(true)
	stMatch    = lipgloss.NewStyle().Foreground(lipgloss.Green).Bold(true)
	stAttached = lipgloss.NewStyle().Foreground(lipgloss.Cyan)
	stExited   = lipgloss.NewStyle().Foreground(lipgloss.Yellow)
	stFailed   = lipgloss.NewStyle().Foreground(lipgloss.Red)
	stDim      = lipgloss.NewStyle().Faint(true)
	stKey      = lipgloss.NewStyle().Bold(true)
	stWarn     = lipgloss.NewStyle().Foreground(lipgloss.Yellow)
)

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
	gen     int // listing round, results of older ones are dropped
	session string
	shell   string
	check   hostCheck
	memory  memory // where hosts opened are remembered

	input   textinput.Model
	spinner spinner.Model

	rows   []row
	cursor int // index into rows, -1 when nothing is selectable
	offset int // first list row shown

	width, height int

	isHost   map[string]bool // cached host checks of queries
	checking map[string]bool
	waiting  string // query Enter was pressed on, until it is known what it opens
	exact    bool   // and it was Ctrl+O instead
	opening  bool   // a session was asked for, until it returns
	status   string // last error, cleared by the next key
}

func newModel(hosts []string, shell, session string) model {
	in := textinput.New()
	in.Prompt = ""
	in.Placeholder = "filter, or type host:name, host or :name"
	s := textinput.DefaultStyles(true)
	plain := lipgloss.NewStyle()
	s.Focused = textinput.StyleState{Text: plain, Placeholder: stDim, Suggestion: stDim, Prompt: plain}
	s.Blurred = s.Focused
	s.Cursor.Color = nil
	s.Cursor.Blink = false
	in.SetStyles(s)
	in.Focus()

	sp := spinner.New(spinner.WithSpinner(spinner.MiniDot), spinner.WithStyle(stDim))

	m := model{
		session:  session,
		shell:    shell,
		check:    newHostCheck(hosts),
		input:    in,
		spinner:  sp,
		cursor:   -1,
		isHost:   map[string]bool{},
		checking: map[string]bool{},
	}
	for _, h := range hosts {
		if m.hostIndex(h) >= 0 {
			continue // given twice
		}
		m.hosts = append(m.hosts, hostEntry{name: h, state: hostLoading})
	}
	m.rebuild(false)
	return m
}

func (m model) Init() tea.Cmd {
	return tea.Batch(m.fetch(), m.spinner.Tick)
}

// listAll starts a new listing round.
func (m *model) listAll() tea.Cmd {
	m.gen++
	for i := range m.hosts {
		m.hosts[i].state = hostLoading
	}
	m.rebuild(false)
	return tea.Batch(m.fetch(), m.spinner.Tick)
}

// fetch asks all hosts at once; they fill in as they answer.
func (m model) fetch() tea.Cmd {
	cmds := make([]tea.Cmd, len(m.hosts))
	for i, h := range m.hosts {
		gen, name := m.gen, h.name
		cmds[i] = func() tea.Msg {
			s, err := listHost(name)
			return listedMsg{gen, name, s, err}
		}
	}
	return tea.Batch(cmds...)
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

func (m model) query() string { return strings.TrimSpace(m.input.Value()) }

// rebuild recomputes the rows from the hosts and the query. With
// reselect the best match gets selected, else the selection stays on the
// same entry if it is still there.
func (m *model) rebuild(reselect bool) {
	prev := m.selectedKey()
	q := m.query()

	var keys []string
	var where [][2]int // host, session (-1 for the host itself)
	for hi, h := range m.hosts {
		if h.state != hostReady {
			continue
		}
		keys = append(keys, h.name)
		where = append(where, [2]int{hi, -1})
		for si, s := range h.sessions {
			keys = append(keys, h.name+":"+s.Name)
			where = append(where, [2]int{hi, si})
		}
	}
	type hit struct {
		match []int
		score int
	}
	hits := map[[2]int]hit{}
	if q == "" {
		for _, w := range where {
			hits[w] = hit{}
		}
	} else {
		for _, f := range fuzzy.FindNoSort(q, keys) {
			hits[where[f.Index]] = hit{f.MatchedIndexes, f.Score}
		}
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
		hh, hostHit := hits[[2]int{hi, -1}]
		var sessions []row
		for si, s := range h.sessions {
			if sh, ok := hits[[2]int{hi, si}]; ok {
				sessions = append(sessions, row{kind: rowSession, host: hi, sess: si,
					key: h.name + ":" + s.Name, match: sh.match, score: sh.score, selectable: true})
			}
		}
		if !hostHit && len(sessions) == 0 {
			continue
		}
		// a host that doesn't match itself still heads its matching sessions
		m.rows = append(m.rows, row{kind: rowHost, host: hi, key: h.name,
			match: hh.match, score: hh.score, selectable: hostHit})
		m.rows = append(m.rows, sessions...)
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
// exact it's what Ctrl+O opens: the query as typed, whatever it matches.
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
func (m model) checkSoon() tea.Cmd {
	q := m.query()
	if !needsHostCheck(q, m.selectedKey()) {
		return nil
	}
	if _, ok := m.isHost[q]; ok || m.checking[q] {
		return nil
	}
	return tea.Tick(150*time.Millisecond, func(time.Time) tea.Msg { return checkDueMsg{q} })
}

func (m *model) checkNow(q string) tea.Cmd {
	m.checking[q] = true
	c := m.check
	c.hosts = nil
	for _, h := range m.hosts {
		c.hosts = append(c.hosts, h.name)
	}
	return func() tea.Msg { return hostCheckMsg{q, c.isHost(q)} }
}

// open opens what Enter (or with exact Ctrl+O) means now, or once that is known. Pressing Enter
// again meanwhile does nothing more: each session asked for would open, one
// after the other. (These methods change the model, so Update calls them
// before it returns it: in "return m, m.open()" Go doesn't say which of the
// two is evaluated first.)
func (m *model) open(exact bool) tea.Cmd {
	if m.opening {
		return nil
	}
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
	m.opening = true
	m.addHost(t.Host)
	cmd := titled{openCommand(t, m.shell), t.String()}
	return tea.Exec(cmd, func(err error) tea.Msg { return openedMsg{t, err} })
}

// addHost lists host, and remembers it for every picker, before a session
// is opened on it: pickers in new tabs list it while the session runs,
// and this one when it returns. The listing then decides if it stays.
// (How the session ended doesn't tell: ssh's 255 is also what a command
// there may end with, and Bubble Tea's own errors come the same way.)
func (m *model) addHost(host string) {
	if m.hostIndex(host) >= 0 {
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

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.input.SetWidth(max(10, m.width-12))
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
		m.rebuild(false)
		if m.waiting != "" {
			cmd := m.open(m.exact)
			return m, cmd
		}
		return m, m.checkSoon()

	case spinner.TickMsg:
		// it stops ticking once all hosts have answered
		if !m.loading() {
			return m, nil
		}
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd

	case checkDueMsg:
		if msg.query != m.query() {
			return m, nil
		}
		if _, ok := m.isHost[msg.query]; ok || m.checking[msg.query] {
			return m, nil
		}
		cmd := m.checkNow(msg.query)
		return m, cmd

	case hostCheckMsg:
		delete(m.checking, msg.query)
		m.isHost[msg.query] = msg.isHost
		if m.waiting != "" && msg.query == m.waiting {
			cmd := m.open(m.exact)
			return m, cmd
		}
		return m, nil

	case openedMsg:
		m.opening = false
		var ee *exec.ExitError
		switch {
		case errors.As(msg.err, &ee) && msg.t.Host != "local" && ee.ExitCode() == 255:
			m.status = fmt.Sprintf("ssh to %s failed", msg.t.Host)
		case msg.err != nil && !errors.As(msg.err, &ee):
			m.status = msg.err.Error()
		}
		// back from a session: a fresh list, as hosts and sessions change
		m.input.SetValue("")
		m.isHost = map[string]bool{}
		cmd := m.listAll()
		return m, cmd

	case tea.KeyPressMsg:
		m.status = ""
		if k := msg.String(); k != "enter" && k != "ctrl+o" {
			m.waiting = "" // any other key takes Enter back
		}
		switch msg.String() {
		case "esc", "ctrl+c", "ctrl+g", "ctrl+q":
			return m, tea.Quit
		case "enter":
			cmd := m.open(false)
			return m, cmd
		case "ctrl+o":
			cmd := m.open(true)
			return m, cmd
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
				m.input.SetValue(k)
				m.input.CursorEnd()
				m.rebuild(true)
			}
			return m, nil
		case "ctrl+r":
			m.isHost = map[string]bool{}
			cmd := m.listAll()
			return m, cmd
		}
	}

	// keys typed, but also pasted text, which is another message
	before := m.input.Value()
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	if m.input.Value() == before {
		return m, cmd
	}
	m.waiting = ""
	m.rebuild(true)
	return m, tea.Batch(cmd, m.checkSoon())
}

func (m model) View() tea.View {
	w := m.width
	if w <= 0 {
		w = 80
	}
	var b strings.Builder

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
	left := " " + stPrompt.Render("❯") + " " + m.input.View()
	b.WriteString(spread(left, stDim.Render(count)+" ", w))
	b.WriteString("\n")
	b.WriteString(stDim.Render(" " + strings.Repeat("─", max(0, w-2))))
	b.WriteString("\n")

	h := m.listHeight()
	shown := 0
	if len(m.hosts) == 0 {
		b.WriteString(stDim.Render(" no hosts yet: type host:name, its host is then listed"))
		b.WriteString("\n")
		shown++
	} else if len(m.rows) == 0 && m.query() != "" {
		b.WriteString(stDim.Render(" no match"))
		b.WriteString("\n")
		shown++
	}
	for i := m.offset; i < len(m.rows) && shown < h; i++ {
		b.WriteString(m.renderRow(i, w))
		b.WriteString("\n")
		shown++
	}
	for ; shown < h; shown++ {
		b.WriteString("\n")
	}

	b.WriteString("\n")
	b.WriteString(truncate(m.hint(), w))
	b.WriteString("\n")
	b.WriteString(stDim.Render(" " + strings.Repeat("─", max(0, w-2))))
	b.WriteString("\n")
	b.WriteString(truncate(keyHelp(), w))

	v := tea.NewView(b.String())
	v.AltScreen = true
	// set again when a session returns, so its title doesn't stay
	v.WindowTitle = pickerTitle
	return v
}

// keyHelp is the line of keys at the bottom (Ctrl+O is only in the hint, when
// it makes a difference, as all wouldn't fit in 80 columns): keys bold, what they do
// dimmed. Bold and faint cancel out in many terminals, so the keys
// aren't dimmed.
func keyHelp() string {
	keys := [][2]string{
		{"Enter", "Attach or create session"},
		{"Tab", "Edit"},
		{"Ctrl+R", "Refresh"},
		{"Esc", "Skip"},
	}
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = stKey.Render(k[0]) + stDim.Render(" "+k[1])
	}
	return " " + strings.Join(parts, stDim.Render(" · "))
}

// hint says what Enter does, or why it can't.
func (m model) hint() string {
	if m.status != "" {
		return " " + stFailed.Render(m.status)
	}
	if m.waiting != "" {
		return " " + stDim.Render("looking up "+m.waiting+"…")
	}
	t, err, wait := m.target(false)
	if errors.Is(err, errNothing) || wait == pendingHosts {
		if m.loading() {
			return " " + m.spinner.View() + stDim.Render(" asking hosts")
		}
		return ""
	}
	if err != nil {
		return " " + stWarn.Render(err.Error())
	}
	s := " " + stPrompt.Render("→") + " " + stHost.Render(t.Host) + ":" + t.Name
	for _, h := range m.hosts {
		if h.name != t.Host || h.state != hostReady {
			continue
		}
		found := false
		for _, se := range h.sessions {
			if se.Name == t.Name {
				found = true
			}
		}
		if !found {
			s += stDim.Render(" (new session)")
		}
	}
	// a session typed in full, but with a name that matches another
	if x, err, _ := m.target(true); err == nil && x != t && strings.Contains(m.query(), ":") {
		s += stDim.Render(" · ") + stKey.Render("Ctrl+O") + stDim.Render(" "+x.String())
	}
	return s
}

func (m model) renderRow(i, w int) string {
	r := m.rows[i]
	h := m.hosts[r.host]
	sel := i == m.cursor

	bar := "  "
	if sel {
		bar = stBar.Render("▌") + " "
	}
	name := func(text string, from int, base lipgloss.Style) string {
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
			b.WriteString(st.Render(string(c)))
		}
		return b.String()
	}

	switch r.kind {
	case rowInfo:
		var right string
		if h.state == hostLoading {
			right = m.spinner.View()
		} else {
			right = stFailed.Faint(true).Render(h.err)
		}
		return spread(bar+stDim.Render(h.name), right+" ", w)

	case rowHost:
		base := stHost
		if sel {
			base = stSelected
		} else if !r.selectable {
			base = stHost.Faint(true)
		}
		right := ""
		if len(h.sessions) == 0 {
			right = stDim.Render("no sessions")
		}
		return spread(bar+name(h.name, 0, base), right+" ", w)

	default:
		s := h.sessions[r.sess]
		base := lipgloss.NewStyle()
		if sel {
			base = stSelected
		}
		var meta []string
		if s.Attached {
			meta = append(meta, stAttached.Render("attached"))
		}
		if s.Exited {
			meta = append(meta, stExited.Render("exited"))
		}
		if t := shortTime(s.Started); t != "" {
			meta = append(meta, stDim.Render(t))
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

// spread puts left and right at the two ends of a line w wide, cutting
// the left one if both don't fit.
func spread(left, right string, w int) string {
	lw, rw := lipgloss.Width(left), lipgloss.Width(right)
	if lw+rw+1 > w {
		left = truncate(left, max(0, w-rw-1))
		lw = lipgloss.Width(left)
	}
	return left + strings.Repeat(" ", max(1, w-lw-rw)) + right
}

func truncate(s string, w int) string {
	if lipgloss.Width(s) <= w {
		return s
	}
	return ansi.Truncate(s, w, "…")
}
