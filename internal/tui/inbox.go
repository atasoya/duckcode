package tui

import (
	"fmt"
	"path/filepath"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/atasoya/duckcode/internal/rpc"
)

var volumes = []string{"quiet", "normal", "chatty"}

type inboxPane struct {
	cursor     int
	scroll     scroller
	dismissing int // item id whose dismiss reason is being typed
	reason     textinput.Model
}

func newInbox() *inboxPane {
	ti := textinput.New()
	ti.Prompt = "why? "
	ti.Placeholder = "optional reason, helps the duck — enter to dismiss, esc to cancel"
	return &inboxPane{reason: ti}
}

func (p *inboxPane) typing() bool { return p.dismissing != 0 }

func (p *inboxPane) help() string {
	if p.typing() {
		return "enter dismiss  ·  esc cancel"
	}
	return "j/k move  ·  a ask about  ·  w write fix  ·  d dismiss  ·  o open file  ·  v volume  ·  r reload"
}

func (p *inboxPane) selected(m *Model) (rpc.Item, bool) {
	if p.cursor < len(m.inbox) {
		return m.inbox[p.cursor], true
	}
	return rpc.Item{}, false
}

func (p *inboxPane) update(m *Model, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.PasteMsg:
		if p.reason.Focused() {
			return pasteInto(&p.reason, msg)
		}
	case inboxMsg:
		if p.cursor >= len(msg.Items) {
			p.cursor = max(0, len(msg.Items)-1)
		}
		return nil
	case tea.KeyPressMsg:
		if p.dismissing != 0 {
			return p.dismissKey(m, msg)
		}
		it, ok := p.selected(m)
		switch msg.String() {
		case "j", "down":
			if p.cursor < len(m.inbox)-1 {
				p.cursor++
			}
		case "k", "up":
			if p.cursor > 0 {
				p.cursor--
			}
		case "g", "home":
			p.cursor = 0
		case "G", "end":
			p.cursor = max(0, len(m.inbox)-1)
		case "r":
			return p.reload(m)
		case "v":
			return p.cycleVolume(m)
		case "d":
			if ok {
				p.dismissing = it.ID
				p.reason.Reset()
				return p.reason.Focus()
			}
		case "a", "enter":
			if ok {
				return tea.Batch(gotoTab(tabAsk), func() tea.Msg { return askAboutMsg{it} })
			}
		case "w":
			if ok {
				return tea.Batch(gotoTab(tabWrite), func() tea.Msg { return writeAboutMsg{it} })
			}
		case "o":
			if ok && it.File != "" {
				return editor(filepath.Join(m.s.root, it.File), it.Line, func(err error) tea.Msg {
					if err != nil {
						return flashMsg{err.Error(), true}
					}
					return nil
				})
			}
		}
	}
	return nil
}

func (p *inboxPane) dismissKey(m *Model, k tea.KeyPressMsg) tea.Cmd {
	switch k.String() {
	case "esc":
		p.dismissing = 0
		p.reason.Blur()
		return nil
	case "enter":
		id, reason := p.dismissing, strings.TrimSpace(p.reason.Value())
		p.dismissing = 0
		p.reason.Blur()
		return func() tea.Msg {
			if err := m.s.call("inbox.dismiss", rpc.DismissParams{ID: id, Reason: reason}, nil, ""); err != nil {
				return flashMsg{err.Error(), true}
			}
			return flashMsg{fmt.Sprintf("dismissed #%d", id), false}
		}
	}
	var cmd tea.Cmd
	p.reason, cmd = p.reason.Update(k)
	return cmd
}

func (p *inboxPane) reload(m *Model) tea.Cmd {
	return func() tea.Msg {
		var res rpc.InboxResult
		if err := m.s.call("inbox.list", nil, &res, ""); err != nil {
			return flashMsg{err.Error(), true}
		}
		return inboxMsg{InboxResult: res}
	}
}

func (p *inboxPane) cycleVolume(m *Model) tea.Cmd {
	next := volumes[0]
	for i, v := range volumes {
		if v == m.volume {
			next = volumes[(i+1)%len(volumes)]
		}
	}
	return func() tea.Msg {
		if err := m.s.call("volume", rpc.VolumeParams{Level: next}, nil, ""); err != nil {
			return flashMsg{err.Error(), true}
		}
		return flashMsg{"volume " + next + " (this session; set the default in Config)", false}
	}
}

func (p *inboxPane) view(m *Model, w, h int) string {
	if len(m.inbox) == 0 {
		msg := "Inbox is empty."
		if m.volume != "" {
			msg += styleDim.Render(fmt.Sprintf("  volume: %s — comments from duck watch, saves and diagnostics land here live.", m.volume))
		}
		return msg
	}
	var lines []string
	from, to := 0, 0
	for i, it := range m.inbox {
		if i == p.cursor {
			from = len(lines)
		}
		loc := ""
		if it.File != "" {
			loc = styleDim.Render(fmt.Sprintf("  %s:%d", it.File, it.Line))
		}
		marker := "  "
		title := it.Title
		if i == p.cursor {
			marker = styleAccent.Render("▸ ")
			title = styleBold.Render(title)
		}
		lines = append(lines, truncate(fmt.Sprintf("%s#%-3d %-10s %s%s", marker, it.ID, severityStyled(it.Severity), title, loc), w))
		if i == p.cursor {
			body := strings.TrimSpace(it.Body)
			if it.Kind != "" && it.Kind != "comment" {
				body = styleDim.Render(it.Kind) + "  " + body
			}
			for _, l := range strings.Split(wrap(body, w-7), "\n") {
				lines = append(lines, "       "+l)
			}
			lines = append(lines, "")
			to = len(lines) - 1
		}
	}
	listH := h
	if p.dismissing != 0 {
		listH = h - 2
	}
	out := p.scroll.clip(lines, from, to, listH)
	if p.dismissing != 0 {
		out += "\n\n" + fmt.Sprintf("dismiss #%d — ", p.dismissing) + p.reason.View()
	}
	return out
}

type (
	askAboutMsg   struct{ item rpc.Item }
	writeAboutMsg struct{ item rpc.Item }
)
