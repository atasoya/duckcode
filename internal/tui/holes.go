package tui

import (
	"fmt"
	"path/filepath"

	tea "charm.land/bubbletea/v2"
	"github.com/atasoya/duckcode/internal/rpc"
)

// holesPane lists the 🦆 YOUR TURN markers the duck left for the user.
type holesPane struct {
	holes  []rpc.Hole
	loaded bool
	cursor int
	scroll scroller
}

type holesMsg struct {
	holes []rpc.Hole
	err   error
}

func newHoles() *holesPane { return &holesPane{} }

func (p *holesPane) typing() bool { return false }

func (p *holesPane) help() string {
	return "j/k move  ·  enter open in $EDITOR  ·  w ask the duck to fill it  ·  r reload"
}

func (p *holesPane) load(m *Model) tea.Cmd {
	return func() tea.Msg {
		var hs []rpc.Hole
		err := m.s.call("holes", nil, &hs, "")
		return holesMsg{hs, err}
	}
}

func (p *holesPane) update(m *Model, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case connectedMsg, tabEnterMsg, refreshMsg:
		return p.load(m)
	case holesMsg:
		if msg.err != nil {
			return nil // status shows the daemon state; don't flash on every refresh
		}
		p.holes, p.loaded = msg.holes, true
		if p.cursor >= len(p.holes) {
			p.cursor = max(0, len(p.holes)-1)
		}
	case tea.KeyPressMsg:
		var h rpc.Hole
		ok := p.cursor < len(p.holes)
		if ok {
			h = p.holes[p.cursor]
		}
		switch msg.String() {
		case "j", "down":
			if p.cursor < len(p.holes)-1 {
				p.cursor++
			}
		case "k", "up":
			if p.cursor > 0 {
				p.cursor--
			}
		case "r":
			return p.load(m)
		case "enter", "o":
			if ok {
				return editor(filepath.Join(m.s.root, h.File), h.Line, func(err error) tea.Msg {
					if err != nil {
						return flashMsg{err.Error(), true}
					}
					return refreshMsg{}
				})
			}
		case "w":
			if ok {
				target := fmt.Sprintf("fill the hole at @%s line %d: %s", filepath.Join(m.s.root, h.File), h.Line, h.Text)
				return tea.Batch(gotoTab(tabWrite), func() tea.Msg { return writeTargetMsg{target, false} })
			}
		}
	}
	return nil
}

func (p *holesPane) view(m *Model, w, h int) string {
	if !p.loaded {
		return styleDim.Render("loading…")
	}
	if len(p.holes) == 0 {
		return "No holes left. " + styleDim.Render("The duck marks parts it leaves for you with 🦆 YOUR TURN.")
	}
	var lines []string
	for i, hl := range p.holes {
		marker := "  "
		loc := styleCyan.Render(fmt.Sprintf("%s:%d", hl.File, hl.Line))
		if i == p.cursor {
			marker = styleAccent.Render("▸ ")
		}
		lines = append(lines, truncate(fmt.Sprintf("%s%s  %s", marker, loc, hl.Text), w))
	}
	return p.scroll.clip(lines, p.cursor, p.cursor, h)
}
