package main

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"inspector_claude/internal/session"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type fileStat struct {
	mod  time.Time
	size int64
}

func statFile(p string) (fileStat, error) {
	fi, err := os.Stat(p)
	if err != nil {
		return fileStat{}, err
	}
	return fileStat{fi.ModTime(), fi.Size()}, nil
}

// --- styles (adaptive: readable in light and dark terminals) ---------------

var (
	cAccent = lipgloss.AdaptiveColor{Light: "#0059b3", Dark: "#6cb6ff"}
	cDim    = lipgloss.AdaptiveColor{Light: "#6a6a6a", Dark: "#9a9a9a"}
	cUser   = lipgloss.AdaptiveColor{Light: "#0a7d1a", Dark: "#7ee787"}
	cClaude = lipgloss.AdaptiveColor{Light: "#8250df", Dark: "#c297ff"}
	cTool   = lipgloss.AdaptiveColor{Light: "#b35900", Dark: "#ffab70"}

	stTitle     = lipgloss.NewStyle().Bold(true).Foreground(cAccent)
	stDim       = lipgloss.NewStyle().Foreground(cDim)
	stSel       = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#ffffff")).Background(cAccent)
	stSelIdle   = lipgloss.NewStyle().Foreground(cAccent).Background(lipgloss.AdaptiveColor{Light: "#dbe7f3", Dark: "#33383f"})
	stHit       = lipgloss.NewStyle().Bold(true)
	stMatch     = lipgloss.NewStyle().Foreground(lipgloss.Color("#000000")).Background(lipgloss.AdaptiveColor{Light: "#ffe066", Dark: "#ffd33d"})
	stUserHdr   = lipgloss.NewStyle().Bold(true).Foreground(cUser)
	stClaudeHdr = lipgloss.NewStyle().Bold(true).Foreground(cClaude)
	stToolHdr   = lipgloss.NewStyle().Foreground(cTool)
	stThink     = lipgloss.NewStyle().Foreground(cDim).Italic(true)

	// inline markdown styles
	stPlain     = lipgloss.NewStyle()
	stBold      = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.AdaptiveColor{Light: "#111111", Dark: "#ffffff"})
	stItalic    = lipgloss.NewStyle().Italic(true)
	stCode      = lipgloss.NewStyle().Foreground(cAccent)
	stCodeBlock = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "#6a737d", Dark: "#b7c0cc"})
	stHeading   = lipgloss.NewStyle().Bold(true).Foreground(cAccent)
	stBullet    = lipgloss.NewStyle().Foreground(cAccent)
	stQuote     = lipgloss.NewStyle().Foreground(cDim).Italic(true)
	stTableHead = lipgloss.NewStyle().Bold(true)
	stLive      = lipgloss.NewStyle().Bold(true).Foreground(cUser)

	// source badges
	stBadgeTW  = lipgloss.NewStyle().Foreground(cTool) // tidewave / sdk-ts
	stBadgeCLI = lipgloss.NewStyle().Foreground(cDim)  // Claude Code CLI
)

// badgeStyle picks the color for a session's source badge.
func badgeStyle(s session.Session) lipgloss.Style {
	if s.Entrypoint == "sdk-ts" {
		return stBadgeTW
	}
	return stBadgeCLI
}

type mode int

const (
	modeList     mode = iota // flat chronological list across all projects
	modeProjects             // two-pane: projects left, that project's sessions right
	modeDetail               // one session's chat
	modeTOC                  // table of contents (questions + answers) of the open session
)

// tocLine is one navigable line of the detail-view table of contents: a
// question or a final answer, with the snippet shown and the dLines index to
// jump to.
type tocLine struct {
	label string
	line  int  // index into dLines
	user  bool // true = question, false = Claude answer
}

// projGroup is the sessions of one project (directory), for the projects view.
type projGroup struct {
	Name     string
	Path     string
	Latest   time.Time
	Sessions []session.Session
}

type model struct {
	all      []session.Session
	filtered []session.Session
	input    textinput.Model
	cursor   int // index into filtered
	top      int // first visible row in list
	mode     mode
	w, h     int

	// projects view
	groups     []projGroup
	projCursor int
	sessCursor int
	activePane int // 0 = projects (left), 1 = sessions (right)

	// detail state
	dTitle      string
	rawLines    []Line // tagged source lines (kept to re-wrap/re-filter cheaply)
	dLines      []Line // wrapped display lines (after tech filter)
	dTop        int
	matches     []int // indices into dLines containing the detail query
	matchPos    int
	techLevel   int       // detail level: 0 = questions + answers, 1 = + narration, 2 = + tech
	toc         []tocLine // table of contents for the open session (built on entering modeTOC)
	tocCursor   int       // selected entry in the TOC view
	returnMode  mode      // browse mode to return to when leaving detail
	detailQuery string    // in-chat search term (independent of the global search)
	dinput      textinput.Model
	isearch     bool   // in-chat search prompt is active
	isearchPrev string // detailQuery to restore if the in-chat search is cancelled
	err         error

	// live-follow state (detail view tails the file as it grows; read-only)
	cur     session.Session
	curPath string
	curMod  time.Time
	curSize int64
	follow  bool

	flash string // transient status message (e.g. "opened in browser")
}

func newModel(sessions []session.Session) model {
	ti := textinput.New()
	ti.Placeholder = "search all transcripts…"
	ti.Prompt = "🔍 "
	ti.Focus()
	di := textinput.New()
	di.Placeholder = "search in this chat…"
	di.Prompt = "/"
	m := model{all: sessions, input: ti, dinput: di, follow: true}
	m.refilter()
	return m
}

// tickMsg drives the live-follow poll while a session is open.
type tickMsg time.Time

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m model) Init() tea.Cmd { return tea.Batch(textinput.Blink, tick()) }

func (m *model) query() string { return strings.ToLower(strings.TrimSpace(m.input.Value())) }

func (m *model) refilter() {
	m.filtered = filterSessions(m.all, m.input.Value())
	m.cursor, m.top = 0, 0
	m.groups = groupsOf(m.filtered)
	m.projCursor, m.sessCursor, m.activePane = 0, 0, 0
}

// groupsOf buckets sessions by project directory, newest project first. Input
// is assumed already sorted newest-first, so each bucket stays newest-first too.
func groupsOf(sessions []session.Session) []projGroup {
	idx := map[string]int{}
	var groups []projGroup
	for _, s := range sessions {
		key := s.ProjectPath
		if key == "" {
			key = s.Project
		}
		i, ok := idx[key]
		if !ok {
			i = len(groups)
			idx[key] = i
			groups = append(groups, projGroup{Name: s.Project, Path: key})
		}
		groups[i].Sessions = append(groups[i].Sessions, s)
		if t := s.SortTime(); t.After(groups[i].Latest) {
			groups[i].Latest = t
		}
	}
	sort.SliceStable(groups, func(a, b int) bool { return groups[a].Latest.After(groups[b].Latest) })
	return groups
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		if m.mode == modeDetail {
			m.rebuildDetail() // re-wrap to new width
		}
		return m, nil
	case tickMsg:
		if m.mode == modeDetail && m.follow && m.fileChanged() {
			m.reloadDetail()
		}
		return m, tick() // keep the single poll loop alive
	case resumedMsg:
		if msg.err != nil {
			m.flash = "resume failed: " + msg.err.Error()
		} else {
			m.flash = "back from claude ↩"
			if m.mode == modeDetail && m.fileChanged() {
				m.reloadDetail() // the chat likely grew while we were in claude
			}
		}
		return m, nil
	case tea.KeyMsg:
		m.flash = "" // transient; cleared on the next key, set again by handlers
		switch m.mode {
		case modeDetail:
			return m.updateDetail(msg)
		case modeTOC:
			return m.updateTOC(msg)
		case modeProjects:
			return m.updateProjects(msg)
		default:
			return m.updateList(msg)
		}
	}
	return m, nil
}

func (m model) updateList(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m, tea.Quit
	case "tab":
		m.mode = modeProjects
		return m, nil
	case "esc":
		if m.input.Value() != "" {
			m.input.SetValue("")
			m.refilter()
			return m, nil
		}
		return m, tea.Quit
	case "up":
		if m.cursor > 0 {
			m.cursor--
		}
		return m, nil
	case "down", "ctrl+n":
		if m.cursor < len(m.filtered)-1 {
			m.cursor++
		}
		return m, nil
	case "pgup":
		m.cursor -= m.listRows()
		if m.cursor < 0 {
			m.cursor = 0
		}
		return m, nil
	case "pgdown":
		m.cursor += m.listRows()
		if m.cursor > len(m.filtered)-1 {
			m.cursor = len(m.filtered) - 1
		}
		return m, nil
	case "enter":
		if len(m.filtered) > 0 {
			m.openDetail(m.filtered[m.cursor])
		}
		return m, nil
	case "ctrl+o":
		if len(m.filtered) > 0 {
			m.openSession(m.filtered[m.cursor])
		}
		return m, nil
	case "ctrl+p":
		if len(m.filtered) > 0 {
			m.exportPDF(m.filtered[m.cursor], pdfQA)
		}
		return m, nil
	case "ctrl+r":
		if len(m.filtered) > 0 {
			return m, resumeCmd(m.filtered[m.cursor])
		}
		return m, nil
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	m.refilter()
	return m, cmd
}

func (m model) updateProjects(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m, tea.Quit
	case "tab":
		m.mode = modeList
		return m, nil
	case "esc":
		if m.input.Value() != "" {
			m.input.SetValue("")
			m.refilter()
			return m, nil
		}
		return m, tea.Quit
	case "left":
		m.activePane = 0
		return m, nil
	case "right":
		if m.curSessions() > 0 {
			m.activePane = 1
		}
		return m, nil
	case "up":
		m.moveProjects(-1)
		return m, nil
	case "down", "ctrl+n":
		m.moveProjects(1)
		return m, nil
	case "enter":
		if m.activePane == 0 {
			if m.curSessions() > 0 {
				m.activePane = 1
			}
			return m, nil
		}
		if m.curSessions() > 0 {
			m.openDetail(m.groups[m.projCursor].Sessions[m.sessCursor])
		}
		return m, nil
	case "ctrl+o":
		if m.curSessions() > 0 {
			m.openSession(m.groups[m.projCursor].Sessions[m.sessCursor])
		}
		return m, nil
	case "ctrl+p":
		if m.curSessions() > 0 {
			m.exportPDF(m.groups[m.projCursor].Sessions[m.sessCursor], pdfQA)
		}
		return m, nil
	case "ctrl+r":
		if m.curSessions() > 0 {
			return m, resumeCmd(m.groups[m.projCursor].Sessions[m.sessCursor])
		}
		return m, nil
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	m.refilter()
	return m, cmd
}

// curSessions is the session count of the currently selected project (0-safe).
func (m *model) curSessions() int {
	if m.projCursor < 0 || m.projCursor >= len(m.groups) {
		return 0
	}
	return len(m.groups[m.projCursor].Sessions)
}

func (m *model) moveProjects(d int) {
	if len(m.groups) == 0 {
		return
	}
	if m.activePane == 0 {
		m.projCursor = clamp(m.projCursor+d, 0, len(m.groups)-1)
		m.sessCursor = 0 // reset session selection when switching projects
	} else {
		m.sessCursor = clamp(m.sessCursor+d, 0, m.curSessions()-1)
	}
}

func (m model) updateDetail(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.isearch {
		return m.updateISearch(msg)
	}
	page := m.detailRows()
	switch msg.String() {
	case "ctrl+c":
		return m, tea.Quit
	case "esc", "q", "backspace", "left", "h":
		m.mode = m.returnMode
		return m, nil
	case "/":
		m.isearchPrev = m.detailQuery
		m.isearch = true
		m.dinput.SetValue("")
		m.detailQuery = ""
		m.rebuildDetail()
		return m, m.dinput.Focus()
	case "up", "k":
		m.dTop = max(0, m.dTop-1)
	case "down", "j":
		m.dTop = m.clampTop(m.dTop + 1)
	case "pgup", "ctrl+b":
		m.dTop = max(0, m.dTop-page)
	case "pgdown", "ctrl+f", " ":
		m.dTop = m.clampTop(m.dTop + page)
	case "g", "home":
		m.dTop = 0
	case "G", "end":
		m.dTop = m.clampTop(len(m.dLines))
	case "n":
		m.jumpMatch(1)
	case "N":
		m.jumpMatch(-1)
	case "shift+down":
		m.jumpQA(1) // next question/answer (n/N are taken by search)
	case "shift+up":
		m.jumpQA(-1)
	case "c":
		m.buildTOC()
		if cur, _ := m.qaPos(); cur > 0 {
			m.tocCursor = cur - 1 // preselect the Q&A we're currently on
		} else {
			m.tocCursor = 0
		}
		m.mode = modeTOC
		return m, nil
	case "t":
		m.techLevel = (m.techLevel + 1) % 3
		m.rebuildDetail()
		m.dTop = m.clampTop(m.dTop)
	case "r":
		m.reloadDetail() // manual reload (Cmd-R is captured by the terminal/OS)
	case "f":
		m.follow = !m.follow
		if m.follow && m.fileChanged() {
			m.reloadDetail()
		}
	case "ctrl+o":
		m.openSession(m.cur) // render to HTML and open in the browser
	case "ctrl+p":
		m.exportPDF(m.cur, m.techLevel) // PDF at the detail level on screen
	case "ctrl+r", "R":
		return m, resumeCmd(m.cur) // continue this chat in claude, in its own cwd
	}
	return m, nil
}

// updateISearch handles keys while the in-chat search prompt is active. It edits
// only detailQuery, never the global search, so the list filter is untouched.
func (m model) updateISearch(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m, tea.Quit
	case "enter":
		m.isearch = false
		m.dinput.Blur()
		if len(m.matches) > 0 {
			m.matchPos = m.firstMatchFrom(m.dTop)
			m.dTop = m.clampTop(m.matches[m.matchPos])
		}
		return m, nil
	case "esc":
		m.isearch = false
		m.dinput.Blur()
		m.detailQuery = m.isearchPrev // restore the query we had before "/"
		m.rebuildDetail()
		m.dTop = m.clampTop(m.dTop)
		return m, nil
	}
	var cmd tea.Cmd
	m.dinput, cmd = m.dinput.Update(msg)
	m.detailQuery = strings.ToLower(strings.TrimSpace(m.dinput.Value()))
	m.rebuildDetail()
	if len(m.matches) > 0 { // live jump to the first hit for feedback while typing
		m.matchPos = m.firstMatchFrom(m.dTop)
		m.dTop = m.clampTop(m.matches[m.matchPos])
	}
	return m, cmd
}

func (m *model) openDetail(s session.Session) {
	entries, err := session.ReadEntries(s.Path)
	m.err = err
	m.cur = s
	m.curPath = s.Path
	m.dTitle = fmt.Sprintf("%s  ·  %s  ·  %s", s.Project, s.ID, s.Branch)
	if src := s.Source(); src != "" {
		m.dTitle += "  ·  " + src
	}
	m.rawLines = renderEntries(entries)
	m.returnMode = m.mode
	m.mode = modeDetail
	m.detailQuery = m.query() // adopt the global search on entry
	m.isearch = false
	m.dTop, m.matchPos = 0, 0
	m.rebuildDetail()
	if len(m.matches) > 0 {
		m.dTop = m.clampTop(m.matches[0])
	}
	m.snapshotStat()
}

// rebuildDetail re-filters and re-wraps rawLines into display lines. Prose is
// word-wrapped; code and table lines are kept intact (hard-cut if too wide).
func (m *model) rebuildDetail() {
	width := m.w - 2
	if width < 20 {
		width = 20
	}
	var out []Line
	for _, l := range m.rawLines {
		// Detail levels: 0 hides tech and intermediate narration, 1 hides only
		// tech, 2 shows everything.
		if m.techLevel <= 1 && l.Kind.tech() {
			continue
		}
		if m.techLevel == 0 && l.Step {
			continue
		}
		switch l.Kind {
		case kCode, kTableHead, kTableRow, kTableSep:
			out = append(out, Line{Text: fitPlain(l.Text, width), Kind: l.Kind, Step: l.Step})
		default:
			for _, w := range wrap(l.Text, width) {
				out = append(out, Line{Text: w, Kind: l.Kind, Step: l.Step})
			}
		}
	}
	for len(out) > 0 && out[0].Text == "" {
		out = out[1:]
	}
	m.dLines = out

	m.matches = m.matches[:0]
	if q := m.detailQuery; q != "" {
		for i, l := range m.dLines {
			if strings.Contains(strings.ToLower(l.Text), q) {
				m.matches = append(m.matches, i)
			}
		}
	}
}

// firstMatchFrom returns the index (into m.matches) of the first match at or
// after display line `top`, wrapping to the first match if none is below.
func (m *model) firstMatchFrom(top int) int {
	for i, ln := range m.matches {
		if ln >= top {
			return i
		}
	}
	return 0
}

// --- live follow (read-only file tailing) ----------------------------------

func (m *model) snapshotStat() {
	if fi, err := statFile(m.curPath); err == nil {
		m.curMod, m.curSize = fi.mod, fi.size
	}
}

// fileChanged reports whether the open transcript has grown or been touched
// since the last snapshot.
func (m *model) fileChanged() bool {
	fi, err := statFile(m.curPath)
	if err != nil {
		return false
	}
	return fi.size != m.curSize || !fi.mod.Equal(m.curMod)
}

// reloadDetail re-reads the transcript, preserving scroll — but sticking to the
// bottom if we were already there, so the view tails new turns live.
func (m *model) reloadDetail() {
	atBottom := m.dTop >= m.maxTop()
	entries, err := session.ReadEntries(m.curPath)
	m.err = err
	m.rawLines = renderEntries(entries)
	m.rebuildDetail()
	if atBottom {
		m.dTop = m.maxTop()
	} else {
		m.dTop = m.clampTop(m.dTop)
	}
	m.snapshotStat()
}

func (m *model) maxTop() int {
	if t := len(m.dLines) - m.detailRows(); t > 0 {
		return t
	}
	return 0
}

// openSession renders a session to a standalone HTML file and opens it in the
// default browser (no server needed). It records a status flash either way.
func (m *model) openSession(s session.Session) {
	entries, err := session.ReadEntries(s.Path)
	if err != nil {
		m.flash = "open failed: " + err.Error()
		return
	}
	path, err := writeSessionHTML(s, entries)
	if err != nil {
		m.flash = "open failed: " + err.Error()
		return
	}
	if err := openInBrowser(path); err != nil {
		m.flash = "wrote " + path + " (open failed: " + err.Error() + ")"
		return
	}
	m.flash = "opened in browser ↗"
}

// exportPDF renders a session to a PDF file and hands it to the system's PDF
// viewer, from where it can be printed or saved. detail mirrors the "t" levels:
// 0 = questions + answers, 1 = + narration, 2 = + tool calls and results.
func (m *model) exportPDF(s session.Session, detail int) {
	entries, err := session.ReadEntries(s.Path)
	if err != nil {
		m.flash = "pdf failed: " + err.Error()
		return
	}
	path, err := savePDF(s, entries, detail)
	if err != nil {
		m.flash = "pdf failed: " + err.Error()
		return
	}
	if err := openInBrowser(path); err != nil {
		m.flash = "wrote " + path + " (open failed: " + err.Error() + ")"
		return
	}
	m.flash = "pdf opened ↗"
}

func (m *model) jumpMatch(dir int) {
	if len(m.matches) == 0 {
		return
	}
	m.matchPos = (m.matchPos + dir + len(m.matches)) % len(m.matches)
	m.dTop = m.clampTop(m.matches[m.matchPos])
}

// isQAAnchor reports whether display line i is a question or a final-answer role
// header — the colored lines the HTML view lets you jump between.
func (m *model) isQAAnchor(i int) bool {
	l := m.dLines[i]
	return l.Kind == kHeaderYou || (l.Kind == kHeaderClaude && !l.Step)
}

// qaPos returns the current question/answer position and the total count, for
// the status bar (mirrors the HTML "Pos" readout). "Current" is the last anchor
// at or above the top of the viewport.
func (m *model) qaPos() (cur, total int) {
	for i := range m.dLines {
		if !m.isQAAnchor(i) {
			continue
		}
		total++
		if i <= m.dTop {
			cur = total
		}
	}
	return cur, total
}

// jumpQA scrolls to the next (dir>0) or previous (dir<0) question/answer,
// bringing its role header to the top. It clamps at the ends (no wrap).
func (m *model) jumpQA(dir int) {
	if dir > 0 {
		for i := m.dTop + 1; i < len(m.dLines); i++ {
			if m.isQAAnchor(i) {
				m.dTop = m.clampTop(i)
				return
			}
		}
		return
	}
	for i := m.dTop - 1; i >= 0; i-- {
		if m.isQAAnchor(i) {
			m.dTop = m.clampTop(i)
			return
		}
	}
}

// buildTOC collects the question/answer entries of the current display lines
// into the TOC (in order), each pointing back at its dLines index. The label is
// the first non-empty line following the role header.
func (m *model) buildTOC() {
	var items []tocLine
	for i := 0; i < len(m.dLines); i++ {
		if !m.isQAAnchor(i) {
			continue
		}
		snip := ""
		for j := i + 1; j < len(m.dLines); j++ {
			if m.isQAAnchor(j) {
				break
			}
			if s := strings.TrimSpace(stripMarkers(m.dLines[j].Text)); s != "" {
				snip = s
				break
			}
		}
		if snip == "" {
			snip = "…"
		}
		items = append(items, tocLine{label: snip, line: i, user: m.dLines[i].Kind == kHeaderYou})
	}
	m.toc = items
}

// updateTOC drives the table-of-contents view: move the cursor, jump to the
// selected question/answer on enter, or return to the chat with c/esc.
func (m model) updateTOC(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	last := len(m.toc) - 1
	switch msg.String() {
	case "ctrl+c":
		return m, tea.Quit
	case "esc", "q", "c", "left", "h":
		m.mode = modeDetail
		return m, nil
	case "up", "k":
		if m.tocCursor > 0 {
			m.tocCursor--
		}
	case "down", "j", "ctrl+n":
		if m.tocCursor < last {
			m.tocCursor++
		}
	case "g", "home":
		m.tocCursor = 0
	case "G", "end":
		if last >= 0 {
			m.tocCursor = last
		}
	case "enter", "right", "l", " ":
		if last >= 0 {
			m.dTop = m.clampTop(m.toc[m.tocCursor].line)
		}
		m.mode = modeDetail
		return m, nil
	}
	return m, nil
}

func (m model) viewTOC() string {
	var b strings.Builder
	cur := 0
	if len(m.toc) > 0 {
		cur = m.tocCursor + 1
	}
	b.WriteString(stTitle.Render(trunc(m.dTitle, m.w)) + "\n")
	b.WriteString(stDim.Render(fmt.Sprintf("Table of Contents  ·  %d/%d", cur, len(m.toc))) + "\n")
	b.WriteString(stDim.Render(strings.Repeat("─", m.w)) + "\n")

	rows := m.detailRows()
	top := 0
	if m.tocCursor >= rows {
		top = m.tocCursor - rows + 1
	}
	end := min(top+rows, len(m.toc))
	for i := top; i < end; i++ {
		it := m.toc[i]
		marker := "●"
		if it.user {
			marker = "▶"
		}
		if i == m.tocCursor {
			b.WriteString(stSel.Render(fitPlain(marker+" "+it.label, m.w)))
		} else {
			mst := stClaudeHdr
			if it.user {
				mst = stUserHdr
			}
			b.WriteString(mst.Render(marker) + " " + stDim.Render(trunc(it.label, m.w-2)))
		}
		b.WriteString("\n")
	}
	for i := end; i < top+rows; i++ {
		b.WriteString("\n")
	}
	b.WriteString(stDim.Render(strings.Repeat("─", m.w)) + "\n")
	b.WriteString(stDim.Render("↑↓/jk select · enter jump · g/G top/bottom · c/esc back"))
	return b.String()
}

// --- view ------------------------------------------------------------------

func (m model) View() string {
	if m.w == 0 {
		return "loading…"
	}
	switch m.mode {
	case modeDetail:
		return m.viewDetail()
	case modeTOC:
		return m.viewTOC()
	case modeProjects:
		return m.viewProjects()
	default:
		return m.viewList()
	}
}

func (m model) viewList() string {
	var b strings.Builder
	header := stTitle.Render("inspector — Claude Code transcripts")
	count := stDim.Render(fmt.Sprintf("  %d / %d sessions", len(m.filtered), len(m.all)))
	b.WriteString(header + count + "\n")
	b.WriteString(m.input.View() + "\n")
	b.WriteString(stDim.Render(strings.Repeat("─", m.w)) + "\n")

	rows := m.listRows()
	if m.cursor < m.top {
		m.top = m.cursor
	}
	if m.cursor >= m.top+rows {
		m.top = m.cursor - rows + 1
	}
	q := m.query()
	end := min(m.top+rows, len(m.filtered))
	for i := m.top; i < end; i++ {
		b.WriteString(m.renderRow(m.filtered[i], i == m.cursor, q) + "\n")
	}
	for i := end; i < m.top+rows; i++ {
		b.WriteString("\n")
	}
	b.WriteString(stDim.Render(strings.Repeat("─", m.w)) + "\n")
	foot := "↑↓ move · enter open · ^o browser · ^p pdf · ^r resume · tab projects · type search · esc clear/quit"
	if m.flash != "" {
		foot = m.flash
	}
	b.WriteString(stDim.Render(foot))
	return b.String()
}

// viewProjects is the two-pane browser: projects (newest first) on the left,
// the selected project's sessions on the right.
func (m model) viewProjects() string {
	var b strings.Builder
	header := stTitle.Render("inspector — by project")
	count := stDim.Render(fmt.Sprintf("  %d projects · %d sessions", len(m.groups), len(m.filtered)))
	b.WriteString(header + count + "\n")
	b.WriteString(m.input.View() + "\n")
	b.WriteString(stDim.Render(strings.Repeat("─", m.w)) + "\n")

	rows := m.listRows()
	leftW := m.w * 2 / 5
	leftW = clamp(leftW, 16, 40)
	rightW := m.w - leftW - 3
	if rightW < 10 {
		rightW = 10
	}

	left := m.projectColumn(rows, leftW)
	right := m.sessionColumn(rows, rightW)
	sep := stDim.Render("│")
	for i := 0; i < rows; i++ {
		b.WriteString(left[i] + " " + sep + " " + right[i] + "\n")
	}
	b.WriteString(stDim.Render(strings.Repeat("─", m.w)) + "\n")
	foot := "tab list · ←/→ pane · ↑↓ move · enter open · ^o browser · ^p pdf · ^r resume · esc quit"
	if m.flash != "" {
		foot = m.flash
	}
	b.WriteString(stDim.Render(foot))
	return b.String()
}

// projectColumn renders exactly `rows` fixed-width (`w`) lines for the left pane.
func (m model) projectColumn(rows, w int) []string {
	out := make([]string, 0, rows)
	top := scrollTop(m.projCursor, rows, len(m.groups))
	end := min(top+rows, len(m.groups))
	for i := top; i < end; i++ {
		g := m.groups[i]
		line := fitPlain(fmt.Sprintf("%s  %s (%d)", g.Latest.Format("2006-01-02"), g.Name, len(g.Sessions)), w)
		out = append(out, m.styleCell(line, i == m.projCursor, 0))
	}
	return padCol(out, rows, w)
}

// sessionColumn renders the right pane: the selected project's sessions.
func (m model) sessionColumn(rows, w int) []string {
	out := make([]string, 0, rows)
	if m.curSessions() == 0 {
		return padCol(out, rows, w)
	}
	sessions := m.groups[m.projCursor].Sessions
	q := m.query()
	top := scrollTop(m.sessCursor, rows, len(sessions))
	end := min(top+rows, len(sessions))
	for i := top; i < end; i++ {
		s := sessions[i]
		hits := ""
		if q != "" {
			hits = fmt.Sprintf(" [%d]", s.Matches(q))
		}
		line := fitPlain(fmt.Sprintf("%s %-3s %s%s", s.SortTime().Format("2006-01-02"), s.Badge(), oneLine(s.Title()), hits), w)
		out = append(out, m.styleCell(line, i == m.sessCursor, 1))
	}
	return padCol(out, rows, w)
}

// styleCell highlights a selected cell, strongly if its pane is active, dimly if
// not (so you can see the remembered selection in the inactive pane).
func (m model) styleCell(line string, selected bool, pane int) string {
	if !selected {
		return line
	}
	if m.activePane == pane {
		return stSel.Render(line)
	}
	return stSelIdle.Render(line)
}

func (m model) renderRow(s session.Session, selected bool, q string) string {
	date := "          "
	if !s.SortTime().IsZero() {
		date = s.SortTime().Format("2006-01-02")
	}
	badge := fmt.Sprintf("%-3s", s.Badge())
	hitsPlain := ""
	if q != "" {
		hitsPlain = fmt.Sprintf(" [%d]", s.Matches(q))
	}
	// meta includes the badge width so the title budget stays correct
	meta := fmt.Sprintf("%s  %-16s %3dm %s", date, trunc(s.Project, 16), s.MsgCount, badge)
	title := oneLine(s.Title())
	avail := m.w - lipgloss.Width(meta) - len(hitsPlain) - 4
	if avail < 10 {
		avail = 10
	}
	if selected {
		line := fmt.Sprintf("%s  %s%s", meta, trunc(title, avail), hitsPlain)
		return stSel.Render(trunc(line, m.w))
	}
	head := fmt.Sprintf("%s  %-16s %3dm ", date, trunc(s.Project, 16), s.MsgCount)
	return stDim.Render(head) + badgeStyle(s).Render(badge) + "  " + trunc(title, avail) + stHit.Render(hitsPlain)
}

func (m model) viewDetail() string {
	var b strings.Builder
	b.WriteString(stTitle.Render(trunc(m.dTitle, m.w)) + "\n")
	match := ""
	if len(m.matches) > 0 {
		match = fmt.Sprintf("  match %d/%d", m.matchPos+1, len(m.matches))
	}
	qcur, qtot := m.qaPos()
	viewMode := [...]string{"Q&A", "+ narration", "full"}[m.techLevel]
	status := stDim.Render(fmt.Sprintf("line %d/%d  ·  pos %d/%d%s  ·  tech %d/3 %s  ·  ", m.dTop+1, len(m.dLines), qcur, qtot, match, m.techLevel+1, viewMode))
	if m.follow {
		status += stLive.Render("● live")
	} else {
		status += stDim.Render("paused")
	}
	if m.flash != "" {
		status += stHit.Render("   " + m.flash)
	}
	b.WriteString(status + "\n")
	b.WriteString(stDim.Render(strings.Repeat("─", m.w)) + "\n")

	rows := m.detailRows()
	q := m.detailQuery
	end := min(m.dTop+rows, len(m.dLines))
	for i := m.dTop; i < end; i++ {
		b.WriteString(renderKindLine(m.dLines[i], q) + "\n")
	}
	for i := end; i < m.dTop+rows; i++ {
		b.WriteString("\n")
	}
	b.WriteString(stDim.Render(strings.Repeat("─", m.w)) + "\n")
	if m.isearch {
		b.WriteString(m.dinput.View())
	} else {
		b.WriteString(stDim.Render("↑↓/jk scroll · ⇧↑↓ Q&A · c toc · / search · n/N match · t tech · f follow · ^o browser · ^p pdf · ^r resume · esc back"))
	}
	return b.String()
}

// --- line styling (markdown + search highlight) ----------------------------

// span is a run of text with one style, the unit the highlighter splits on.
type span struct {
	text  string
	style lipgloss.Style
}

// renderKindLine styles one display line by its kind, then overlays search
// highlighting for the active query.
func renderKindLine(l Line, q string) string {
	switch l.Kind {
	case kHeaderYou:
		return stUserHdr.Render(l.Text)
	case kHeaderClaude:
		return stClaudeHdr.Render(l.Text)
	case kThinking:
		return stThink.Render(l.Text)
	case kMeta, kAgent:
		// Machine-written turns and subagent transcripts: dimmed, with their
		// headers and boundaries picked out so the fold is easy to see.
		if t := strings.TrimSpace(l.Text); strings.HasPrefix(t, "⚑") || strings.HasPrefix(t, "⟲") ||
			strings.HasPrefix(t, "⚙") || strings.HasPrefix(t, "╭") || strings.HasPrefix(t, "╰") {
			return emit(overlay([]span{{l.Text, stToolHdr}}, q))
		}
		return emit(overlay([]span{{l.Text, stThink}}, q))
	case kTool:
		if strings.HasPrefix(strings.TrimSpace(l.Text), "⚙") {
			return emit(overlay([]span{{l.Text, stToolHdr}}, q))
		}
		return emit(overlay([]span{{l.Text, stThink}}, q))
	case kCode:
		return emit(overlay([]span{{l.Text, stCodeBlock}}, q))
	case kTableSep:
		return stDim.Render(l.Text)
	case kTableHead:
		return emit(overlay(tableSpans(l.Text, true), q))
	case kTableRow:
		return emit(overlay(tableSpans(l.Text, false), q))
	default:
		return emit(overlay(inlineSpans(l.Text), q))
	}
}

// inlineSpans parses a prose line into styled spans, recognizing headings,
// bullets, blockquotes, bold, inline code and italics.
func inlineSpans(line string) []span {
	i := 0
	for i < len(line) && line[i] == ' ' {
		i++
	}
	indent, rest := line[:i], line[i:]
	lead := []span{{indent, stPlain}}

	switch {
	case strings.HasPrefix(rest, "> "):
		return append([]span{{indent, stPlain}, {"▏ ", stQuote}}, parseEmphasis(strings.TrimPrefix(rest, "> "), stQuote)...)
	case isHeading(rest):
		return append(lead, parseEmphasis(headingText(rest), stHeading)...)
	case bulletPrefix(rest):
		return append([]span{{indent, stPlain}, {"• ", stBullet}}, parseEmphasis(rest[2:], stPlain)...)
	default:
		return append(lead, parseEmphasis(rest, stPlain)...)
	}
}

// parseEmphasis splits text into spans on `code`, **bold** and *italic*.
func parseEmphasis(s string, base lipgloss.Style) []span {
	var spans []span
	rs := []rune(s)
	var buf []rune
	flush := func() {
		if len(buf) > 0 {
			spans = append(spans, span{string(buf), base})
			buf = buf[:0]
		}
	}
	for i := 0; i < len(rs); i++ {
		switch {
		case rs[i] == '`':
			if j := idxRune(rs, '`', i+1); j > i {
				flush()
				spans = append(spans, span{string(rs[i+1 : j]), stCode})
				i = j
				continue
			}
		case rs[i] == '*' && i+1 < len(rs) && rs[i+1] == '*':
			if j := idxSeq(rs, i+2); j > i {
				flush()
				spans = append(spans, span{string(rs[i+2 : j]), stBold})
				i = j + 1
				continue
			}
		case rs[i] == '*':
			if j := idxRune(rs, '*', i+1); j > i {
				flush()
				spans = append(spans, span{string(rs[i+1 : j]), stItalic})
				i = j
				continue
			}
		}
		buf = append(buf, rs[i])
	}
	flush()
	return spans
}

// tableSpans styles a pre-aligned table row: dim pipes, bold header cells.
func tableSpans(line string, head bool) []span {
	cell := stPlain
	if head {
		cell = stTableHead
	}
	var spans []span
	var buf []rune
	for _, r := range line {
		if r == '│' {
			if len(buf) > 0 {
				spans = append(spans, span{string(buf), cell})
				buf = buf[:0]
			}
			spans = append(spans, span{"│", stDim})
			continue
		}
		buf = append(buf, r)
	}
	if len(buf) > 0 {
		spans = append(spans, span{string(buf), cell})
	}
	return spans
}

// overlay splits spans on case-insensitive matches of q, styling matches with
// stMatch so search hits stay visible over any markdown styling.
func overlay(spans []span, q string) []span {
	if q == "" {
		return spans
	}
	var out []span
	for _, sp := range spans {
		low := strings.ToLower(sp.text)
		rest := sp.text
		for {
			idx := strings.Index(low, q)
			if idx < 0 {
				if rest != "" {
					out = append(out, span{rest, sp.style})
				}
				break
			}
			if idx > 0 {
				out = append(out, span{rest[:idx], sp.style})
			}
			out = append(out, span{rest[idx : idx+len(q)], stMatch})
			rest = rest[idx+len(q):]
			low = low[idx+len(q):]
		}
	}
	return out
}

func emit(spans []span) string {
	var b strings.Builder
	for _, sp := range spans {
		b.WriteString(sp.style.Render(sp.text))
	}
	return b.String()
}

func isHeading(s string) bool {
	n := 0
	for n < len(s) && s[n] == '#' {
		n++
	}
	return n >= 1 && n <= 6 && n < len(s) && s[n] == ' '
}

func headingText(s string) string {
	return strings.TrimLeft(strings.TrimLeft(s, "#"), " ")
}

func bulletPrefix(s string) bool {
	return len(s) >= 2 && (s[0] == '-' || s[0] == '*' || s[0] == '+') && s[1] == ' '
}

func idxRune(rs []rune, r rune, from int) int {
	for i := from; i < len(rs); i++ {
		if rs[i] == r {
			return i
		}
	}
	return -1
}

// idxSeq finds the next "**" at or after `from`, returning the index of its
// first '*'.
func idxSeq(rs []rune, from int) int {
	for i := from; i+1 < len(rs); i++ {
		if rs[i] == '*' && rs[i+1] == '*' {
			return i
		}
	}
	return -1
}

// --- geometry helpers ------------------------------------------------------

func (m model) listRows() int   { return max(1, m.h-5) }
func (m model) detailRows() int { return max(1, m.h-5) }

func (m model) clampTop(t int) int {
	maxTop := len(m.dLines) - m.detailRows()
	if maxTop < 0 {
		maxTop = 0
	}
	if t > maxTop {
		t = maxTop
	}
	if t < 0 {
		t = 0
	}
	return t
}

// wrap word-wraps s to width, preserving leading indentation of the source line.
func wrap(s string, width int) []string {
	if s == "" {
		return []string{""}
	}
	indent := s[:len(s)-len(strings.TrimLeft(s, " "))]
	if len(indent) >= width {
		indent = ""
	}
	words := strings.Fields(s)
	if len(words) == 0 {
		return []string{""}
	}
	var out []string
	line := indent
	for _, w := range words {
		switch {
		case line == indent && line == "":
			line = w
		case len(line)+1+len(w) <= width || strings.TrimSpace(line) == "":
			if strings.TrimSpace(line) == "" {
				line += w
			} else {
				line += " " + w
			}
		default:
			out = append(out, line)
			line = indent + w
		}
		// hard-break a single word longer than width
		for len(line) > width {
			out = append(out, line[:width])
			line = indent + line[width:]
		}
	}
	out = append(out, line)
	return out
}

func stripANSI(s string) string { return s } // hits already width-safe; placeholder

// scrollTop keeps `cursor` visible within a window of `rows` over `n` items.
func scrollTop(cursor, rows, n int) int {
	if cursor < rows {
		return 0
	}
	top := cursor - rows + 1
	if top > n-rows {
		top = n - rows
	}
	if top < 0 {
		top = 0
	}
	return top
}

// fitPlain truncates or space-pads s to exactly w visible runes (assumes
// single-width runes, which holds for dates and Latin project/session names).
func fitPlain(s string, w int) string {
	if w <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) > w {
		if w == 1 {
			return string(r[:1])
		}
		return string(r[:w-1]) + "…"
	}
	return s + strings.Repeat(" ", w-len(r))
}

// padCol pads a column to `rows` lines, each a blank cell of width w.
func padCol(col []string, rows, w int) []string {
	blank := strings.Repeat(" ", w)
	for len(col) < rows {
		col = append(col, blank)
	}
	return col
}

func clamp(v, lo, hi int) int {
	if hi < lo {
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
