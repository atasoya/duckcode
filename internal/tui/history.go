package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/atasoya/duckcode/internal/rpc"
)

// historyPane lists past conversations: ask threads, write requests and
// plan sessions. Ask threads can be continued in the Ask tab.
type historyPane struct {
	list    []rpc.ConversationInfo
	loaded  bool
	cursor  int
	scroll  scroller
	filter  textinput.Model
	open    *rpc.Conversation // being read
	log     logView
	loading bool
}

type (
	historyListMsg struct {
		list []rpc.ConversationInfo
		err  error
	}
	historyOpenMsg struct {
		conv rpc.Conversation
		err  error
		cont bool // continue it in Ask once loaded
	}
)

func newHistory() *historyPane {
	ti := textinput.New()
	ti.Prompt = "/"
	ti.Placeholder = "filter by title or kind"
	return &historyPane{filter: ti, log: newLogView()}
}

func (p *historyPane) typing() bool { return p.filter.Focused() }

func (p *historyPane) help() string {
	switch {
	case p.filter.Focused():
		return "type to filter  ·  enter/esc done"
	case p.open != nil:
		return "c continue in Ask  ·  j/k scroll  ·  D delete  ·  esc back"
	}
	return "j/k move  ·  enter read  ·  c continue in Ask  ·  / filter  ·  D delete  ·  r reload"
}

func (p *historyPane) load(m *Model) tea.Cmd {
	return func() tea.Msg {
		var list []rpc.ConversationInfo
		err := m.s.call("history.list", nil, &list, "")
		return historyListMsg{list, err}
	}
}

func (p *historyPane) get(m *Model, id int, cont bool) tea.Cmd {
	p.loading = true
	return func() tea.Msg {
		var c rpc.Conversation
		err := m.s.call("history.get", rpc.HistoryParams{ID: id}, &c, "")
		c.ID = id
		return historyOpenMsg{c, err, cont}
	}
}

// visible is the list after the filter.
func (p *historyPane) visible() []rpc.ConversationInfo {
	f := strings.ToLower(strings.TrimSpace(p.filter.Value()))
	if f == "" {
		return p.list
	}
	var out []rpc.ConversationInfo
	for _, c := range p.list {
		if strings.Contains(strings.ToLower(c.Title), f) || strings.Contains(c.Kind, f) {
			out = append(out, c)
		}
	}
	return out
}

func (p *historyPane) update(m *Model, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.PasteMsg:
		if p.filter.Focused() {
			return pasteInto(&p.filter, msg)
		}
	case tabEnterMsg, connectedMsg, refreshMsg, askDoneMsg:
		if p.open != nil {
			return tea.Batch(p.load(m), p.get(m, p.open.ID, false))
		}
		return p.load(m)
	case historyListMsg:
		if msg.err == nil {
			p.list, p.loaded = msg.list, true
		}
		if n := len(p.visible()); p.cursor >= n {
			p.cursor = max(0, n-1)
		}
	case historyOpenMsg:
		p.loading = false
		if msg.err != nil {
			if p.open != nil && p.open.ID == msg.conv.ID {
				p.open = nil // deleted elsewhere
			}
			return fail(msg.err)
		}
		if msg.cont {
			return p.continueIn(msg.conv)
		}
		c := msg.conv
		reopened := p.open != nil && p.open.ID == c.ID
		p.open = &c
		p.log.set(renderTurns(c.Turns))
		if !reopened {
			p.log.follow = false
			p.log.vp.GotoTop()
		}
	case tea.KeyPressMsg:
		if p.filter.Focused() {
			switch msg.String() {
			case "enter", "esc":
				p.filter.Blur()
				return nil
			}
			var cmd tea.Cmd
			p.filter, cmd = p.filter.Update(msg)
			p.cursor = 0
			return cmd
		}
		if p.loading {
			return nil
		}
		if p.open != nil {
			return p.openKey(m, msg.String())
		}
		vis := p.visible()
		var cur rpc.ConversationInfo
		ok := p.cursor < len(vis)
		if ok {
			cur = vis[p.cursor]
		}
		switch msg.String() {
		case "j", "down":
			if p.cursor < len(vis)-1 {
				p.cursor++
			}
		case "k", "up":
			if p.cursor > 0 {
				p.cursor--
			}
		case "g", "home":
			p.cursor = 0
		case "G", "end":
			p.cursor = max(0, len(vis)-1)
		case "/":
			return p.filter.Focus()
		case "esc":
			p.filter.Reset()
		case "r":
			return p.load(m)
		case "enter", "l":
			if ok {
				return p.get(m, cur.ID, false)
			}
		case "c":
			if ok {
				if cur.Kind != "ask" {
					return flash("only ask conversations can be continued; open it with enter to read it", true)
				}
				return p.get(m, cur.ID, true)
			}
		case "D":
			if ok {
				return p.delete(m, cur.ID, cur.Title)
			}
		}
	}
	return nil
}

func (p *historyPane) openKey(m *Model, key string) tea.Cmd {
	switch key {
	case "esc", "h", "backspace", "q":
		p.open = nil
	case "c":
		if p.open.Kind != "ask" {
			return flash("only ask conversations can be continued", true)
		}
		return p.continueIn(*p.open)
	case "D":
		return p.delete(m, p.open.ID, p.open.Title)
	default:
		p.log.scroll(key)
	}
	return nil
}

func (p *historyPane) continueIn(c rpc.Conversation) tea.Cmd {
	return tea.Batch(gotoTab(tabAsk), func() tea.Msg { return continueMsg{c} })
}

func (p *historyPane) delete(m *Model, id int, title string) tea.Cmd {
	return confirmThen(fmt.Sprintf("Delete conversation #%d %q? This cannot be undone.", id, title), func() tea.Cmd {
		p.open = nil
		return func() tea.Msg {
			if err := m.s.call("history.delete", rpc.HistoryParams{ID: id}, nil, ""); err != nil {
				return flashMsg{err.Error(), true}
			}
			return refreshMsg{}
		}
	})
}

func (p *historyPane) view(m *Model, w, h int) string {
	if p.open != nil {
		c := p.open
		head := fmt.Sprintf("%s %s %s  %s", styleAccent.Render(fmt.Sprintf("#%d", c.ID)), kindBadge(c.Kind), styleBold.Render(c.Title),
			styleDim.Render(fmt.Sprintf("started %s · %s", when(c.Created), plural(len(c.Turns), "turn"))))
		return truncate(head, w) + "\n" + p.log.view(w, h-1)
	}
	top := ""
	if p.filter.Focused() || p.filter.Value() != "" {
		p.filter.SetWidth(w - 4)
		top = p.filter.View()
	}
	listH := h
	if top != "" {
		listH--
	}
	vis := p.visible()
	var body string
	switch {
	case !p.loaded:
		body = styleDim.Render("loading…")
	case len(p.list) == 0:
		body = "No history yet. " + styleDim.Render("Questions, reviews, write requests and plan sessions are kept here, per repo.")
	case len(vis) == 0:
		body = styleDim.Render("nothing matches the filter")
	default:
		var lines []string
		for i, c := range vis {
			marker, title := "  ", c.Title
			if i == p.cursor {
				marker, title = styleAccent.Render("▸ "), styleBold.Render(title)
			}
			meta := styleDim.Render(fmt.Sprintf("%s · %s", plural(c.Turns, "turn"), when(c.Updated)))
			lines = append(lines, truncate(fmt.Sprintf("%s%s %s %s  %s", marker, styleDim.Render(fmt.Sprintf("#%-4d", c.ID)), kindBadge(c.Kind), title, meta), w))
		}
		body = p.scroll.clip(lines, p.cursor, p.cursor, listH)
	}
	if top != "" {
		return top + "\n" + body
	}
	return body
}

func kindBadge(kind string) string {
	label := fmt.Sprintf("%-5s", kind)
	switch kind {
	case "ask":
		return styleAccent.Render(label)
	case "write":
		return styleCyan.Render(label)
	case "plan":
		return styleOK.Render(label)
	}
	return styleDim.Render(label)
}

// when formats a time relative to now for recent times.
func when(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case t.Year() == time.Now().Year():
		return t.Local().Format("Jan 2 15:04")
	}
	return t.Local().Format("Jan 2 2006")
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
