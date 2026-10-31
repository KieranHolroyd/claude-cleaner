package main

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

type screen int

const (
	scrScanning screen = iota
	scrBrowse
	scrConfirm1
	scrConfirm2
	scrDeleting
	scrDone
)

type group struct {
	kind      Kind
	name      string
	items     []*Item
	collapsed bool
}

type row struct {
	g  *group
	it *Item // nil → group header
}

type model struct {
	opt     *Options
	plugins []*Plugin
	dry     bool
	prog    *tea.Program

	scr       screen
	scanner   *Scanner
	items     []*Item
	groups    []*group
	rows      []row
	cursor    int
	offset    int
	w, h      int
	enriching bool // sizes still being measured
	checking  bool // git / process safety checks still running
	scanStart time.Time
	scanDur   time.Duration
	enrichDur time.Duration
	spin      int

	filter    string
	filtering bool
	sortBy    int

	planned []*Item
	typed   string
	run     *DeleteRun
	flash   string

	gen int

	qmu   sync.Mutex
	queue []func()
}

type (
	// gen ties async results to the scan that produced them, so a rescan
	// can't be unlocked by a previous scan's late "checks done".
	scanDoneMsg struct {
		gen   int
		items []*Item
	}
	enrichDoneMsg struct{ gen int }
	safeDoneMsg   struct{ gen int }
	deleteDoneMsg struct{}
	tickMsg       struct{}
)

func newModel(opt *Options, plugins []*Plugin, dry bool) *model {
	return &model{opt: opt, plugins: plugins, dry: dry, scr: scrScanning}
}

// post queues a mutation from a background goroutine; the UI applies the
// queue in batches on each tick so thousands of updates cost a few renders.
func (m *model) post(f func()) {
	m.qmu.Lock()
	m.queue = append(m.queue, f)
	m.qmu.Unlock()
}

func (m *model) drain() bool {
	m.qmu.Lock()
	q := m.queue
	m.queue = nil
	m.qmu.Unlock()
	for _, f := range q {
		f()
	}
	return len(q) > 0
}

func (m *model) send(msg tea.Msg) {
	if m.prog != nil {
		m.prog.Send(msg)
	}
}

func tick() tea.Cmd {
	return tea.Tick(80*time.Millisecond, func(time.Time) tea.Msg { return tickMsg{} })
}

func (m *model) startScan() tea.Cmd {
	m.scr = scrScanning
	m.rows, m.groups, m.items, m.planned = nil, nil, nil, nil
	m.cursor, m.offset = 0, 0
	m.enrichDur = 0
	m.scanStart = time.Now()
	m.scanner = NewScanner(m.opt, m.plugins)
	m.gen++
	s, gen := m.scanner, m.gen
	return func() tea.Msg { return scanDoneMsg{gen, s.Scan()} }
}

func (m *model) Init() tea.Cmd { return tea.Batch(m.startScan(), tick()) }

func (m *model) autoSelect() {
	for _, it := range m.items {
		if !it.Selectable() {
			it.Selected = false
		} else if !it.Touched {
			it.Selected = it.suggest(m.opt)
		}
	}
}

var sortNames = []string{"size", "age", "path"}

func (m *model) rebuild() {
	m.clamp() // cursor may have been moved past either end
	var cur *Item
	var curG *group
	if r, ok := m.current(); ok {
		cur, curG = r.it, r.g
	}
	if m.groups == nil {
		idx := map[string]*group{}
		for _, it := range m.items {
			key := it.Kind.Section() + "\x00" + it.Group
			g := idx[key]
			if g == nil {
				g = &group{kind: it.Kind, name: it.Group}
				idx[key] = g
				m.groups = append(m.groups, g)
			}
			g.items = append(g.items, it)
		}
		for _, g := range m.groups {
			g.collapsed = len(m.items) > 60 && len(g.items) > 8
		}
	}
	for _, g := range m.groups {
		items := g.items
		sort.SliceStable(items, func(i, j int) bool {
			a, b := items[i], items[j]
			switch m.sortBy {
			case 1:
				return a.ModTime.Before(b.ModTime)
			case 2:
				return a.Path < b.Path
			}
			if a.Size != b.Size {
				return a.Size > b.Size
			}
			return a.Path < b.Path
		})
	}
	sort.SliceStable(m.groups, func(i, j int) bool {
		a, b := m.groups[i], m.groups[j]
		if a.kind != b.kind {
			return a.kind < b.kind
		}
		return groupBytes(a, false) > groupBytes(b, false)
	})
	f := strings.ToLower(m.filter)
	m.rows = m.rows[:0]
	for _, g := range m.groups {
		var vis []*Item
		for _, it := range g.items {
			if it.Deleted {
				continue
			}
			if f == "" || strings.Contains(strings.ToLower(it.Path+" "+it.Group+" "+it.Label+" "+it.Project), f) {
				vis = append(vis, it)
			}
		}
		if len(vis) == 0 {
			continue
		}
		m.rows = append(m.rows, row{g: g})
		if !g.collapsed || f != "" {
			for _, it := range vis {
				m.rows = append(m.rows, row{g: g, it: it})
			}
		}
	}
	prev := m.cursor
	found := false
	for i, r := range m.rows {
		if (cur != nil && r.it == cur) || (cur == nil && r.it == nil && r.g == curG) {
			m.cursor, found = i, true
			break
		}
	}
	if !found && curG != nil {
		for i, r := range m.rows {
			if r.it == nil && r.g == curG {
				m.cursor, found = i, true
				break
			}
		}
	}
	if !found {
		m.cursor = prev // item and group gone (filtered/deleted): stay put
	}
	m.clamp()
}

func groupBytes(g *group, selectedOnly bool) int64 {
	var b int64
	for _, it := range g.items {
		if it.Deleted || it.Size < 0 || it.covered() {
			continue
		}
		if !selectedOnly || it.Selected {
			b += it.Size
		}
	}
	return b
}

func (m *model) visibleItems(g *group) []*Item {
	f := strings.ToLower(m.filter)
	var out []*Item
	for _, it := range g.items {
		if it.Deleted {
			continue
		}
		if f == "" || strings.Contains(strings.ToLower(it.Path+" "+it.Group+" "+it.Label+" "+it.Project), f) {
			out = append(out, it)
		}
	}
	return out
}

// current returns the row under the cursor; ok is false when the list is
// empty or the cursor is out of range (never index rows directly).
func (m *model) current() (row, bool) {
	if m.cursor < 0 || m.cursor >= len(m.rows) {
		return row{}, false
	}
	return m.rows[m.cursor], true
}

func (m *model) listHeight() int { return max(3, m.h-8) }

func (m *model) clamp() {
	if m.cursor >= len(m.rows) {
		m.cursor = len(m.rows) - 1
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
	lh := m.listHeight()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+lh {
		m.offset = m.cursor - lh + 1
	}
	if m.offset > max(0, len(m.rows)-lh) {
		m.offset = max(0, len(m.rows)-lh)
	}
	if m.offset < 0 {
		m.offset = 0
	}
}

func setSel(it *Item, v bool) {
	if it.Selectable() {
		it.Selected = v
		it.Touched = true
	}
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.clamp()
		return m, nil
	case tickMsg:
		m.spin++
		if m.drain() && (m.scr == scrBrowse || m.scr == scrConfirm1) {
			m.autoSelect()
			m.rebuild()
		}
		return m, tick()
	case scanDoneMsg:
		if msg.gen != m.gen {
			return m, nil
		}
		m.items = msg.items
		m.scanDur = time.Since(m.scanStart)
		m.groups = nil
		m.scr = scrBrowse
		m.enriching, m.checking = true, true
		for _, it := range m.items {
			it.Selected = false
		}
		m.rebuild()
		s, gen := m.scanner, m.gen
		start := time.Now()
		go s.Enrich(m.items, m.post, func() { m.send(safeDoneMsg{gen}) }, func() {
			d := time.Since(start)
			m.post(func() {
				if m.gen == gen {
					m.enrichDur = d
				}
			})
			m.send(enrichDoneMsg{gen})
		})
		return m, nil
	case safeDoneMsg:
		if msg.gen != m.gen {
			return m, nil
		}
		m.drain()
		m.checking = false
		m.autoSelect()
		m.rebuild()
		return m, nil
	case enrichDoneMsg:
		if msg.gen != m.gen {
			return m, nil
		}
		m.drain()
		m.enriching = false
		m.autoSelect()
		m.rebuild()
		return m, nil
	case deleteDoneMsg:
		m.drain()
		m.scr = scrDone
		return m, nil
	case tea.KeyMsg:
		return m.key(msg)
	}
	return m, nil
}

func (m *model) key(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	s := k.String()
	if s == "ctrl+c" {
		if m.scr == scrDeleting {
			m.flash = "deletion in progress; it can't be interrupted safely, wait for it to finish"
			return m, nil
		}
		return m, tea.Quit
	}
	switch m.scr {
	case scrScanning:
		if s == "q" || s == "esc" {
			return m, tea.Quit
		}
	case scrBrowse:
		if k.Type == tea.KeyRunes && len(k.Runes) > 1 && !m.filtering && !k.Paste {
			// fast typing arrives batched ("ad"); treat each rune as a key
			var cmds []tea.Cmd
			for _, r := range k.Runes {
				_, c := m.browseKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
				cmds = append(cmds, c)
				if m.scr != scrBrowse {
					break // never let batched input run past a confirmation screen
				}
			}
			return m, tea.Batch(cmds...)
		}
		return m.browseKey(k)
	case scrConfirm1:
		if len(k.Runes) > 1 || k.Paste {
			return m, nil // a confirmation must be a deliberate single keypress
		}
		switch s {
		case "y", "Y":
			m.scr = scrConfirm2
			m.typed = ""
		case "n", "N", "esc", "q", "backspace":
			m.scr = scrBrowse
		}
	case scrConfirm2:
		switch k.Type {
		case tea.KeyEsc:
			m.scr = scrBrowse
		case tea.KeyEnter:
			if m.typed == "DELETE" {
				return m, m.startDelete()
			}
			m.flash = "type DELETE exactly (capitals) to confirm, or esc to go back"
		case tea.KeyBackspace:
			m.typed = dropLastRune(m.typed)
		case tea.KeyRunes:
			if k.Paste {
				m.flash = "type it; pasting isn't accepted here"
				return m, nil
			}
			if len([]rune(m.typed)) < 12 {
				m.typed += string(k.Runes)
			}
		}
	case scrDone:
		switch s {
		case "q", "esc", "enter":
			return m, tea.Quit
		case "r":
			m.run = nil
			return m, m.startScan()
		}
	}
	return m, nil
}

func (m *model) browseKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	s := k.String()
	m.flash = ""
	if m.filtering {
		switch k.Type {
		case tea.KeyEsc:
			m.filtering = false
			m.filter = ""
		case tea.KeyEnter:
			m.filtering = false
		case tea.KeyBackspace:
			m.filter = dropLastRune(m.filter)
		case tea.KeyRunes, tea.KeySpace:
			m.filter += string(k.Runes)
		}
		m.rebuild()
		return m, nil
	}
	cur, _ := m.current()
	lh := m.listHeight()
	switch s {
	case "q", "esc":
		if m.filter != "" {
			m.filter = ""
			m.rebuild()
			return m, nil
		}
		return m, tea.Quit
	case "up", "k":
		m.cursor--
	case "down", "j":
		m.cursor++
	case "pgup", "ctrl+u", "ctrl+b":
		m.cursor -= lh
	case "pgdown", "ctrl+d", "ctrl+f":
		m.cursor += lh
	case "home", "g":
		m.cursor = 0
	case "end", "G":
		m.cursor = len(m.rows) - 1
	case "tab":
		for i := m.cursor + 1; i < len(m.rows); i++ {
			if m.rows[i].it == nil {
				m.cursor = i
				break
			}
		}
	case "shift+tab":
		for i := m.cursor - 1; i >= 0; i-- {
			if m.rows[i].it == nil {
				m.cursor = i
				break
			}
		}
	case " ", "x":
		if cur.g == nil {
			break
		}
		if cur.it != nil {
			setSel(cur.it, !cur.it.Selected)
			m.cursor++
		} else {
			vis := m.visibleItems(cur.g)
			all := true
			for _, it := range vis {
				if it.Selectable() && !it.Selected {
					all = false
				}
			}
			for _, it := range vis {
				setSel(it, !all)
			}
		}
	case "enter", "right", "l":
		if cur.g != nil {
			if cur.it == nil {
				cur.g.collapsed = !cur.g.collapsed
			} else if s == "enter" {
				setSel(cur.it, !cur.it.Selected)
			}
		}
	case "left", "h":
		if cur.g != nil {
			cur.g.collapsed = true
			m.rebuild()
			for i, r := range m.rows {
				if r.it == nil && r.g == cur.g {
					m.cursor = i
				}
			}
		}
	case "e":
		anyOpen := false
		for _, g := range m.groups {
			if !g.collapsed {
				anyOpen = true
			}
		}
		for _, g := range m.groups {
			g.collapsed = anyOpen
		}
	case "a":
		for _, g := range m.groups {
			for _, it := range m.visibleItems(g) {
				setSel(it, true)
			}
		}
	case "n":
		for _, g := range m.groups {
			for _, it := range m.visibleItems(g) {
				setSel(it, false)
			}
		}
	case "i":
		for _, g := range m.groups {
			for _, it := range m.visibleItems(g) {
				setSel(it, !it.Selected)
			}
		}
	case "s":
		for _, it := range m.items {
			it.Touched = false
		}
		m.autoSelect()
		m.flash = "reset to suggested selection"
	case "S":
		// select every item of the same kind (section) as the cursor
		if cur.g != nil {
			for _, g := range m.groups {
				if g.kind == cur.g.kind {
					for _, it := range m.visibleItems(g) {
						setSel(it, true)
					}
				}
			}
		}
	case "/":
		m.filtering = true
	case "o":
		m.sortBy = (m.sortBy + 1) % len(sortNames)
		m.flash = "sort: " + sortNames[m.sortBy]
	case "r":
		return m, m.startScan()
	case "d", "D", "delete":
		if m.checking {
			m.flash = "still running git / in-use safety checks; one moment"
			return m, nil
		}
		m.planned = plan(m.items)
		if len(m.planned) == 0 {
			m.flash = "nothing selected"
			return m, nil
		}
		m.scr = scrConfirm1
		return m, nil
	}
	m.rebuild()
	return m, nil
}

func (m *model) startDelete() tea.Cmd {
	m.run = &DeleteRun{Items: m.planned, Dry: m.dry, Start: time.Now(), Total: planBytes(m.planned)}
	m.scr = scrDeleting
	run := m.run
	return func() tea.Msg {
		done := make(chan struct{})
		run.Run(m.post, func() { close(done) })
		<-done
		return deleteDoneMsg{}
	}
}

// ---------------- view ----------------

var (
	stTitle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("212"))
	stDim    = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	stFaint  = lipgloss.NewStyle().Foreground(lipgloss.Color("239"))
	stSel    = lipgloss.NewStyle().Foreground(lipgloss.Color("42")).Bold(true)
	stWarn   = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
	stBad    = lipgloss.NewStyle().Foreground(lipgloss.Color("203"))
	stGood   = lipgloss.NewStyle().Foreground(lipgloss.Color("78"))
	stHeader = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("111"))
	stCursor = lipgloss.NewStyle().Background(lipgloss.Color("236"))
	stKey    = lipgloss.NewStyle().Foreground(lipgloss.Color("219")).Bold(true)
	stBox    = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("203")).Padding(1, 2)
)

var spinner = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

func (m *model) View() string {
	if m.w == 0 {
		return ""
	}
	switch m.scr {
	case scrScanning:
		n := int64(0)
		if m.scanner != nil {
			n = m.scanner.Dirs.Load()
		}
		return fmt.Sprintf("\n  %s %s scanning… %d dirs (%s)\n", stTitle.Render("claude-cleaner"),
			spinner[m.spin%len(spinner)], n, time.Since(m.scanStart).Round(10*time.Millisecond))
	case scrConfirm1:
		return m.viewConfirm1()
	case scrConfirm2:
		return m.viewConfirm2()
	case scrDeleting, scrDone:
		return m.viewDelete()
	}
	return m.viewBrowse()
}

func (m *model) totals() (n int, b int64, all int64) {
	for _, it := range m.items {
		if it.Deleted || it.covered() {
			continue
		}
		if it.Parent == nil && it.Size > 0 {
			all += it.Size
		}
		if it.Selected && it.Selectable() {
			n++
			if it.Size > 0 {
				b += it.Size
			}
		}
	}
	return
}

func (m *model) viewBrowse() string {
	var sb strings.Builder
	n, b, all := m.totals()
	head := stTitle.Render("claude-cleaner") + stDim.Render(fmt.Sprintf("  %d items · %s found · scan %s",
		len(m.items), human(all), m.scanDur.Round(time.Millisecond)))
	if m.checking {
		head += "  " + stWarn.Render(spinner[m.spin%len(spinner)]+" checking git")
	} else if m.enriching {
		head += "  " + stDim.Render(spinner[m.spin%len(spinner)]+" measuring")
	} else if m.enrichDur > 0 {
		head += stDim.Render(fmt.Sprintf(" · checks %s", m.enrichDur.Round(time.Millisecond)))
	}
	if m.dry {
		head += "  " + stWarn.Render("[dry run]")
	}
	sb.WriteString(head + "\n")
	sb.WriteString(stSel.Render(fmt.Sprintf("selected: %d items · %s", n, human(b))) +
		stDim.Render("   sort: "+sortNames[m.sortBy]))
	if m.filtering || m.filter != "" {
		sb.WriteString("   " + stKey.Render("/") + m.filter)
		if m.filtering {
			sb.WriteString("▏")
		}
	}
	sb.WriteString("\n\n")

	lh := m.listHeight()
	lines := 0
	for i := m.offset; i < len(m.rows) && lines < lh; i++ {
		r := m.rows[i]
		line := m.renderRow(r)
		line = ansi.Truncate(line, m.w-1, "…")
		if i == m.cursor {
			line = stCursor.Render(padRight(line, m.w-1))
		}
		sb.WriteString(line + "\n")
		lines++
	}
	if len(m.rows) == 0 && lines < lh {
		msg := "Nothing to clean up."
		if m.filter != "" {
			msg = "No matches for \"" + m.filter + "\" (esc clears the filter)."
		}
		sb.WriteString(stDim.Render("  "+msg) + "\n")
		lines++
	}
	for ; lines < lh; lines++ {
		sb.WriteString("\n")
	}
	sb.WriteString(m.detail())
	keys := [][2]string{{"space", "toggle"}, {"enter", "expand"}, {"a/n/i", "all/none/invert"}, {"s", "suggested"},
		{"S", "whole section"}, {"/", "filter"}, {"o", "sort"}, {"e", "expand all"}, {"d", "delete"}, {"q", "quit"}}
	var kb []string
	for _, k := range keys {
		kb = append(kb, stKey.Render(k[0])+stDim.Render(" "+k[1]))
	}
	sb.WriteString(ansi.Truncate(strings.Join(kb, "  "), m.w-1, "…"))
	return sb.String()
}

func padRight(s string, w int) string {
	if d := w - ansi.StringWidth(s); d > 0 {
		return s + strings.Repeat(" ", d)
	}
	return s
}

func checkbox(it *Item) string {
	switch {
	case it.Deleted:
		return stGood.Render("[✓]")
	case !it.Selectable():
		return stFaint.Render("[-]")
	case it.covered():
		return stFaint.Render("[~]")
	case it.Selected:
		return stSel.Render("[x]")
	}
	return "[ ]"
}

func (m *model) renderRow(r row) string {
	if r.it == nil {
		g := r.g
		vis := m.visibleItems(g)
		sel, selectable := 0, 0
		for _, it := range vis {
			if it.Selectable() {
				selectable++
				if it.Selected {
					sel++
				}
			}
		}
		box := "[ ]"
		switch {
		case selectable == 0:
			box = stFaint.Render("[-]")
		case sel == selectable:
			box = stSel.Render("[x]")
		case sel > 0:
			box = stSel.Render("[~]")
		}
		arrow := "▾"
		if g.collapsed && m.filter == "" {
			arrow = "▸"
		}
		return fmt.Sprintf("%s %s %s %s", box, arrow, stHeader.Render(g.kind.Section()+" › "+g.name),
			stDim.Render(fmt.Sprintf("%d items · %s · %d selected (%s)", len(vis), human(groupBytes(g, false)), sel, human(groupBytes(g, true)))))
	}
	it := r.it
	nameW := max(20, m.w-62)
	var name string
	switch it.Kind {
	case KindWorktree:
		name = trimLeft(it.Project, nameW/2) + stDim.Render(" › ") + it.Label
	case KindArtifact:
		name = trimLeft(it.Project, nameW-len(it.Label)-3) + stDim.Render(" › ") + it.Label
	default:
		name = trimLeft(it.Label, nameW)
	}
	name = padRight(ansi.Truncate(name, nameW, "…"), nameW)
	size := human(it.Size)
	if it.Size < 0 {
		size = stDim.Render(spinner[(m.spin+it.ID)%len(spinner)])
	}
	return fmt.Sprintf("  %s %s %6s %9s  %s", checkbox(it), name, ago(it.ModTime), size, m.status(it))
}

// trimLeft keeps the right end of s within w display cells ("…/a/b").
func trimLeft(s string, w int) string {
	if w < 4 {
		w = 4
	}
	if ansi.StringWidth(s) <= w {
		return s
	}
	// walk runes from the right so wide (CJK/emoji) chars never straddle the cut
	rs := []rune(s)
	used, i := 0, len(rs)
	for i > 0 {
		cw := ansi.StringWidth(string(rs[i-1]))
		if used+cw > w-1 {
			break
		}
		used += cw
		i--
	}
	return "…" + string(rs[i:])
}

func dropLastRune(s string) string {
	r := []rune(s)
	if len(r) == 0 {
		return s
	}
	return string(r[:len(r)-1])
}

func (m *model) status(it *Item) string {
	if it.DelErr != "" {
		return stBad.Render("failed: " + it.DelErr)
	}
	if it.Blocked != "" {
		return stFaint.Render(it.Blocked)
	}
	if it.covered() {
		return stFaint.Render("removed with its worktree")
	}
	var parts []string
	if it.Kind == KindWorktree {
		switch {
		case it.Stale:
			parts = append(parts, stGood.Render("stale registration"))
		case it.Orphan:
			parts = append(parts, stWarn.Render("orphaned"))
		case it.Changes < 0:
			parts = append(parts, stDim.Render("checking…"))
		case it.Changes == 0 && it.Unreachable == 0:
			parts = append(parts, stGood.Render("clean"))
		}
		if it.Changes > 0 {
			parts = append(parts, stBad.Render(plural(it.Changes, "change")))
		}
		if it.Unreachable > 0 {
			parts = append(parts, stBad.Render(plural(it.Unreachable, "unpushed commit")))
		}
		if it.Locked {
			parts = append(parts, stWarn.Render("locked"))
		}
	}
	if it.Kind == KindArtifact && it.Ignored == 0 {
		parts = append(parts, stWarn.Render("not ignored"))
	}
	if it.Kind == KindArtifact && it.Risk > RiskLow {
		parts = append(parts, stWarn.Render(it.Risk.String()+" risk"))
	}
	if it.Kind == KindCache {
		parts = append(parts, stDim.Render("cache"))
	}
	if it.InUse != "" {
		parts = append(parts, stBad.Render("in use: "+it.InUse))
	}
	return strings.Join(parts, stDim.Render(" · "))
}

func (m *model) detail() string {
	var lines []string
	if r, ok := m.current(); ok {
		if it := r.it; it != nil {
			lines = append(lines, stDim.Render("path ")+tildify(it.Path))
			var info []string
			if it.Branch != "" {
				info = append(info, "branch "+it.Branch)
			}
			if it.Kind == KindWorktree && it.Project != "" {
				info = append(info, "repo "+it.Project)
			}
			if it.Files > 0 {
				info = append(info, fmt.Sprintf("%d files", it.Files))
			}
			if it.Restore != "" {
				info = append(info, "restore: "+it.Restore)
			}
			if it.Note != "" {
				info = append(info, it.Note)
			}
			if it.GitErr != "" {
				info = append(info, it.GitErr)
			}
			lines = append(lines, stDim.Render(strings.Join(info, " · ")))
		} else if r.g != nil {
			lines = append(lines, stDim.Render("space: toggle whole group · enter: expand/collapse"), "")
		}
	}
	for len(lines) < 2 {
		lines = append(lines, "")
	}
	if m.flash != "" {
		lines[1] = stWarn.Render(m.flash)
	}
	for i := range lines {
		lines[i] = ansi.Truncate(lines[i], m.w-1, "…")
	}
	return "\n" + strings.Join(lines, "\n") + "\n"
}

func (m *model) summary() (byGroup []string, warns []string) {
	type agg struct {
		n int
		b int64
	}
	groups := map[string]*agg{}
	var order []string
	warnCount := map[string][]string{}
	var warnOrder []string
	for _, it := range m.planned {
		key := it.Kind.Section() + " › " + it.Group
		if groups[key] == nil {
			groups[key] = &agg{}
			order = append(order, key)
		}
		groups[key].n++
		groups[key].b += max(it.Size, 0)
		for _, w := range it.Warnings() {
			k := w
			for _, prefix := range []string{"in use by", "orphaned", "not created", "locked", "not gitignored", "high risk"} {
				if strings.HasPrefix(w, prefix) {
					k = prefix
				}
			}
			if strings.Contains(w, "uncommitted") {
				k = "uncommitted changes"
			}
			if strings.Contains(w, "only reachable") {
				k = "unpushed commits (lost on delete)"
			}
			if warnCount[k] == nil {
				warnOrder = append(warnOrder, k)
			}
			warnCount[k] = append(warnCount[k], tildify(it.Path)+"  ("+w+")")
		}
	}
	for _, k := range order {
		byGroup = append(byGroup, fmt.Sprintf("%-50s %4d  %9s", k, groups[k].n, human(groups[k].b)))
	}
	for _, k := range warnOrder {
		ex := warnCount[k]
		s := stWarn.Render(fmt.Sprintf("⚠ %d × %s", len(ex), k))
		for i, e := range ex {
			if i == 3 {
				s += "\n    " + stDim.Render(fmt.Sprintf("… and %d more", len(ex)-3))
				break
			}
			s += "\n    " + stDim.Render(e)
		}
		warns = append(warns, s)
	}
	return
}

func (m *model) viewConfirm1() string {
	byGroup, warns := m.summary()
	var sb strings.Builder
	sb.WriteString(stTitle.Render("Confirm 1 of 2") + "\n\n")
	pending := 0
	for _, it := range m.planned {
		if it.Size < 0 {
			pending++
		}
	}
	sizeTxt := human(planBytes(m.planned))
	if pending > 0 {
		sizeTxt = "≥ " + sizeTxt + fmt.Sprintf(", %d still measuring", pending)
	}
	sb.WriteString(fmt.Sprintf("Delete %s permanently (%s)? Nothing goes to the Trash.\n\n",
		stBad.Render(plural(len(m.planned), "item")), stBad.Render(sizeTxt)))
	for _, g := range byGroup {
		sb.WriteString("  " + g + "\n")
	}
	if len(warns) > 0 {
		sb.WriteString("\n" + strings.Join(warns, "\n") + "\n")
	} else {
		sb.WriteString("\n" + stGood.Render("No warnings: everything selected is clean, idle and regenerable.") + "\n")
	}
	sb.WriteString("\nBranches are kept, so committed work stays in the repo.\n\n")
	sb.WriteString(stKey.Render("y") + " continue   " + stKey.Render("n / esc") + " back")
	return stBox.Render(sb.String())
}

func (m *model) viewConfirm2() string {
	var sb strings.Builder
	sb.WriteString(stTitle.Render("Confirm 2 of 2") + "\n\n")
	sb.WriteString(fmt.Sprintf("This permanently deletes %s (%s).\n\n", plural(len(m.planned), "item"), human(planBytes(m.planned))))
	if m.dry {
		sb.WriteString(stWarn.Render("[dry run: nothing will actually be deleted]") + "\n\n")
	}
	sb.WriteString("Type " + stBad.Render("DELETE") + " and press enter:  " + stKey.Render(m.typed+"▏") + "\n\n")
	if m.flash != "" {
		sb.WriteString(stWarn.Render(m.flash) + "\n\n")
	}
	sb.WriteString(stDim.Render("esc to go back"))
	return stBox.Render(sb.String())
}

func (m *model) viewDelete() string {
	r := m.run
	var sb strings.Builder
	freed := r.Prog.bytes.Load()
	el := time.Since(r.Start)
	if e := r.elapsed(); e > 0 {
		el = e
	}
	title := "Deleting…"
	if m.scr == scrDone {
		title = "Done"
		if m.dry {
			title = "Dry run complete (nothing deleted)"
		}
	}
	sb.WriteString(stTitle.Render(title) + "\n\n")
	frac := 0.0
	if r.Total > 0 {
		frac = min(1, float64(freed)/float64(r.Total))
	}
	r.mu.Lock()
	done, failed := r.Done, r.Failed
	logs := append([]string(nil), r.Log...)
	r.mu.Unlock()
	if m.scr == scrDone {
		frac = 1
	}
	bw := max(10, min(60, m.w-20))
	fill := int(frac * float64(bw))
	sb.WriteString(stSel.Render(strings.Repeat("█", fill)) + stFaint.Render(strings.Repeat("░", bw-fill)) +
		fmt.Sprintf(" %3.0f%%\n\n", frac*100))
	rate := float64(freed) / max(el.Seconds(), 0.001)
	sb.WriteString(fmt.Sprintf("freed  %s / %s   (%s/s)\n", human(freed), human(r.Total), human(int64(rate))))
	sb.WriteString(fmt.Sprintf("files  %d   (%.0f/s)\n", r.Prog.files.Load(), float64(r.Prog.files.Load())/max(el.Seconds(), 0.001)))
	sb.WriteString(fmt.Sprintf("items  %d / %d", done, len(r.Items)))
	if failed > 0 {
		sb.WriteString(stBad.Render(fmt.Sprintf("   %d failed", failed)))
	}
	sb.WriteString(fmt.Sprintf("\ntime   %s\n", el.Round(time.Millisecond)))
	var errs []string
	for _, it := range r.Items {
		if it.DelErr != "" {
			errs = append(errs, stBad.Render("✗ ")+tildify(it.Path)+": "+strings.SplitN(it.DelErr, "\n", 2)[0])
		}
	}
	if len(errs) > 0 || len(logs) > 0 {
		sb.WriteString("\n")
		show := append(errs, logs...)
		maxLines := max(3, m.h-16)
		for i, l := range show {
			if i == maxLines {
				sb.WriteString(stDim.Render(fmt.Sprintf("… %d more\n", len(show)-maxLines)))
				break
			}
			sb.WriteString(ansi.Truncate(l, m.w-2, "…") + "\n")
		}
	}
	if m.flash != "" {
		sb.WriteString("\n" + stWarn.Render(m.flash) + "\n")
	}
	if m.scr == scrDone {
		sb.WriteString("\n" + stKey.Render("q") + " quit   " + stKey.Render("r") + " rescan")
	}
	return "\n" + lipgloss.NewStyle().Padding(0, 2).Render(sb.String())
}
