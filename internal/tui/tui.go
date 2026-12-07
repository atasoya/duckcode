// Package tui is duck's full-screen terminal UI. It is one more client of the
// repo's daemon, like the CLI and the Neovim plugin: it never writes source
// files except a patch the user accepted hunk by hunk.
package tui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/atasoya/duckcode/internal/rpc"
)

// Run opens the TUI for the repo at root. It returns a message to print after
// the screen is restored, if any.
func Run(root string) (string, error) {
	s := &session{root: root}
	m := newModel(s)
	p := tea.NewProgram(m)
	s.prog = p
	_, err := p.Run()
	return m.exitNote, err
}

type tab int

const (
	tabInbox tab = iota
	tabAsk
	tabHistory
	tabPlans
	tabWrite
	tabHoles
	tabConfig
	tabSystem
	numTabs
)

var tabNames = [numTabs]string{"Inbox", "Ask", "History", "Plans", "Write", "Holes", "Config", "System"}

// pane is one tab. Every pane sees every non-key message, and key messages
// only while it is the active tab.
type pane interface {
	update(m *Model, msg tea.Msg) tea.Cmd
	view(m *Model, w, h int) string
	help() string
	typing() bool // a text field has focus, so plain keys are text
}

type Model struct {
	s             *session
	width, height int
	tab           tab
	panes         [numTabs]pane

	status    rpc.StatusResult
	connected bool
	inbox     []rpc.Item
	volume    string

	flash    string
	flashErr bool
	confirm  *confirmation
	exitNote string
}

type confirmation struct {
	prompt string
	yes    func() tea.Cmd
}

type (
	flashMsg struct {
		text string
		err  bool
	}
	statusMsg   rpc.StatusResult
	refreshMsg  struct{} // something on disk or in the daemon changed
	gotoTabMsg  struct{ tab tab }
	confirmMsg  confirmation
	quitNoteMsg string
)

func newModel(s *session) *Model {
	m := &Model{s: s}
	m.panes = [numTabs]pane{
		newInbox(), newAsk(), newHistory(), newPlans(), newWrite(), newHoles(), newConfig(), newSystem(),
	}
	return m
}

func (m *Model) Init() tea.Cmd {
	return tea.Batch(m.connect(), func() tea.Msg { return refreshMsg{} })
}

func (m *Model) connect() tea.Cmd {
	return func() tea.Msg {
		if _, err := m.s.client(); err != nil {
			return flashMsg{"daemon: " + err.Error(), true}
		}
		return nil
	}
}

func (m *Model) loadStatus() tea.Cmd {
	return func() tea.Msg {
		var st rpc.StatusResult
		if err := m.s.call("status", nil, &st, ""); err != nil {
			return nil
		}
		return statusMsg(st)
	}
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tea.KeyPressMsg:
		return m, m.key(msg)
	case tea.PasteMsg:
		// Pasted text goes into the active pane's field, not to every pane.
		return m, m.panes[m.tab].update(m, msg)
	case flashMsg:
		m.flash, m.flashErr = msg.text, msg.err
		return m, nil
	case confirmMsg:
		c := confirmation(msg)
		m.confirm = &c
		return m, nil
	case gotoTabMsg:
		m.tab = msg.tab
		return m, nil
	case quitNoteMsg:
		m.exitNote = string(msg)
		return m, tea.Quit
	case statusMsg:
		m.status = rpc.StatusResult(msg)
		return m, nil
	case connectedMsg:
		m.connected = true
		return m, m.broadcast(msg, m.loadStatus())
	case daemonStopped:
		m.connected = false
	case disconnectedMsg:
		m.connected = false
		return m, m.broadcast(msg, flash("daemon connection lost — any action restarts it", true))
	case inboxMsg:
		m.inbox, m.volume = msg.Items, msg.Volume
		var note tea.Cmd
		if msg.New != nil && m.tab != tabInbox {
			note = flash(fmt.Sprintf("🦆 #%d %s — %s", msg.New.ID, severityText(msg.New.Severity), msg.New.Title), false)
		}
		return m, m.broadcast(msg, note, m.loadStatus())
	case refreshMsg:
		return m, m.broadcast(msg, m.loadStatus())
	}
	return m, m.broadcast(msg)
}

func (m *Model) broadcast(msg tea.Msg, extra ...tea.Cmd) tea.Cmd {
	cmds := extra
	for _, p := range m.panes {
		cmds = append(cmds, p.update(m, msg))
	}
	return tea.Batch(cmds...)
}

func (m *Model) key(k tea.KeyPressMsg) tea.Cmd {
	key := k.String()
	if key == "ctrl+c" {
		return tea.Quit
	}
	if m.confirm != nil {
		c := m.confirm
		m.confirm = nil
		if key == "y" || key == "Y" {
			m.flash = ""
			return c.yes()
		}
		return flash("cancelled", false)
	}
	// tab, shift+tab and alt+N switch tabs everywhere. Plain keys (q, digits)
	// only when the pane is not typing or in a modal step.
	active := m.panes[m.tab]
	next := m.tab
	switch {
	case key == "tab":
		next = (m.tab + 1) % numTabs
	case key == "shift+tab":
		next = (m.tab + numTabs - 1) % numTabs
	case strings.HasPrefix(key, "alt+"):
		next = tabNumber(strings.TrimPrefix(key, "alt+"), m.tab)
	case !active.typing() && key == "q":
		return tea.Quit
	case !active.typing():
		next = tabNumber(key, m.tab)
	}
	if next != m.tab {
		m.tab = next
		return m.panes[m.tab].update(m, tabEnterMsg{})
	}
	m.flash = ""
	return active.update(m, k)
}

func tabNumber(key string, cur tab) tab {
	if n, err := strconv.Atoi(key); err == nil && n >= 1 && n <= int(numTabs) {
		return tab(n - 1)
	}
	return cur
}

// tabEnterMsg tells a pane the user just switched to it.
type tabEnterMsg struct{}

func (m *Model) View() tea.View {
	if m.width == 0 {
		return tea.NewView("")
	}
	header := m.header()
	footer := m.footer()
	h := m.height - lipgloss.Height(header) - lipgloss.Height(footer)
	if h < 1 {
		h = 1
	}
	body := m.panes[m.tab].view(m, m.width, h)
	body = lipgloss.NewStyle().Width(m.width).Height(h).MaxHeight(h).Render(body)
	v := tea.NewView(header + "\n" + body + "\n" + footer)
	v.AltScreen = true
	return v
}

func (m *Model) header() string {
	dot := styleErr.Render("●")
	if m.connected {
		dot = styleOK.Render("●")
	}
	info := []string{styleTitle.Render("🦆 duck"), styleDim.Render(filepath.Base(m.s.root))}
	if m.status.Provider != "" {
		info = append(info, "provider "+styleAccent.Render(m.status.Provider))
	}
	if m.volume != "" {
		info = append(info, "volume "+styleAccent.Render(m.volume))
	}
	if m.status.Plan != "" {
		info = append(info, "plan "+styleAccent.Render(m.status.Plan))
	}
	info = append(info, dot+styleDim.Render(" daemon"))
	var tabs []string
	for i, name := range tabNames {
		label := fmt.Sprintf(" %d %s", i+1, name)
		if tab(i) == tabInbox && len(m.inbox) > 0 {
			label += fmt.Sprintf(" (%d)", len(m.inbox))
		}
		label += " "
		if tab(i) == m.tab {
			tabs = append(tabs, styleTabActive.Render(label))
		} else {
			tabs = append(tabs, styleTab.Render(label))
		}
	}
	rule := styleDim.Render(strings.Repeat("─", m.width))
	return truncate(strings.Join(info, "  "), m.width) + "\n" + truncate(strings.Join(tabs, ""), m.width) + "\n" + rule
}

func (m *Model) footer() string {
	line := ""
	switch {
	case m.confirm != nil:
		line = styleWarn.Render(m.confirm.prompt + " [y/N]")
	case m.flash != "" && m.flashErr:
		line = styleErr.Render(m.flash)
	case m.flash != "":
		line = m.flash
	}
	help := m.panes[m.tab].help()
	if m.panes[m.tab].typing() {
		help += fmt.Sprintf("  ·  tab/alt+1-%d switch  ·  ctrl+c quit", numTabs)
	} else {
		help += fmt.Sprintf("  ·  1-%d switch  ·  q quit", numTabs)
	}
	return truncate(line, m.width) + "\n" + truncate(styleDim.Render(help), m.width)
}

// Commands shared by panes.

func flash(text string, isErr bool) tea.Cmd {
	return func() tea.Msg { return flashMsg{text, isErr} }
}

func fail(err error) tea.Cmd { return flash(err.Error(), true) }

func confirmThen(prompt string, yes func() tea.Cmd) tea.Cmd {
	return func() tea.Msg { return confirmMsg{prompt, yes} }
}

func gotoTab(t tab) tea.Cmd { return func() tea.Msg { return gotoTabMsg{t} } }

func refresh() tea.Msg { return refreshMsg{} }

// editor opens file in $VISUAL or $EDITOR (vi by default), at line when > 0,
// suspending the TUI meanwhile.
func editor(file string, line int, done func(error) tea.Msg) tea.Cmd {
	ed := os.Getenv("VISUAL")
	if ed == "" {
		ed = os.Getenv("EDITOR")
	}
	if ed == "" {
		ed = "vi"
	}
	script := ed + ` "$1"`
	if line > 0 {
		script = ed + ` +"$2" "$1"`
	}
	cmd := exec.Command("sh", "-c", script, "sh", file, strconv.Itoa(line))
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		if err != nil {
			err = fmt.Errorf("editor: %w", err)
		}
		return done(err)
	})
}

// Styles.

var (
	colorAccent = lipgloss.Color("#E8B931")
	styleTitle  = lipgloss.NewStyle().Bold(true).Foreground(colorAccent)
	styleAccent = lipgloss.NewStyle().Foreground(colorAccent)
	styleDim    = lipgloss.NewStyle().Faint(true)
	styleBold   = lipgloss.NewStyle().Bold(true)
	styleOK     = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	styleErr    = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	styleWarn   = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	styleCyan   = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	styleSel    = lipgloss.NewStyle().Reverse(true)

	styleTab       = lipgloss.NewStyle().Faint(true)
	styleTabActive = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(colorAccent)
)

func severityText(s rpc.Severity) string {
	switch s {
	case rpc.Blocker:
		return "blocker"
	case rpc.ShouldFix:
		return "should fix"
	}
	return "consider"
}

func severityStyled(s rpc.Severity) string {
	switch s {
	case rpc.Blocker:
		return styleErr.Render("blocker")
	case rpc.ShouldFix:
		return styleWarn.Render("should fix")
	}
	return styleDim.Render("consider")
}

func colorDiff(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		switch {
		case strings.HasPrefix(l, "@@"):
			lines[i] = styleCyan.Render(l)
		case strings.HasPrefix(l, "-"):
			lines[i] = styleErr.Render(l)
		case strings.HasPrefix(l, "+"):
			lines[i] = styleOK.Render(l)
		}
	}
	return strings.Join(lines, "\n")
}

// Layout helpers.

func truncate(s string, w int) string {
	return lipgloss.NewStyle().MaxWidth(w).Render(s)
}

func wrap(s string, w int) string {
	if w < 10 {
		w = 10
	}
	return lipgloss.NewStyle().Width(w).Render(s)
}

// scroller keeps a focused range of lines on screen.
type scroller struct{ off int }

// clip returns the h lines starting at the scroll offset, moving the offset
// just enough to show lines [from, to].
func (s *scroller) clip(lines []string, from, to, h int) string {
	if h < 1 {
		h = 1
	}
	if to-from+1 > h {
		to = from + h - 1
	}
	if from < s.off {
		s.off = from
	}
	if to >= s.off+h {
		s.off = to - h + 1
	}
	if max := len(lines) - h; s.off > max {
		s.off = max
	}
	if s.off < 0 {
		s.off = 0
	}
	end := s.off + h
	if end > len(lines) {
		end = len(lines)
	}
	return strings.Join(lines[s.off:end], "\n")
}

func (m *Model) rel(path string) string {
	if r, err := filepath.Rel(m.s.root, path); err == nil && !strings.HasPrefix(r, "..") {
		return r
	}
	return path
}

// pasteInto puts pasted text into a field, focusing it the way typing would.
func pasteInto(in *textinput.Model, msg tea.PasteMsg) tea.Cmd {
	focus := in.Focus()
	var cmd tea.Cmd
	*in, cmd = in.Update(msg)
	return tea.Batch(focus, cmd)
}

func fillHeight(s string, h int) string {
	return lipgloss.NewStyle().Height(h).MaxHeight(h).Render(s)
}
