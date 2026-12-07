package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/atasoya/duckcode/internal/rpc"
)

// askPane is a conversation with the duck: questions, and reviews of the
// uncommitted diff, streamed into one transcript.
type askPane struct {
	input textinput.Model
	log   logView
	busy  bool
	about *rpc.Item
}

type askDoneMsg struct{ err error }

func newAsk() *askPane {
	ti := textinput.New()
	ti.Prompt = "› "
	ti.Placeholder = "ask the duck — @path adds a file"
	p := &askPane{input: ti, log: newLogView()}
	p.input.Focus()
	return p
}

func (p *askPane) typing() bool { return p.input.Focused() }

func (p *askPane) help() string {
	if p.typing() {
		return "enter send  ·  ctrl+r review diff  ·  pgup/pgdn scroll  ·  esc leave input"
	}
	return "i/enter type  ·  R review diff  ·  j/k scroll  ·  c clear  ·  x drop about"
}

func (p *askPane) update(m *Model, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tabEnterMsg:
		return p.input.Focus()
	case askAboutMsg:
		it := msg.item
		p.about = &it
		p.input.Placeholder = "question about this comment (enter alone: tell me more)"
		return p.input.Focus()
	case deltaMsg:
		if msg.dest == "ask" {
			p.log.append(msg.text)
		}
	case askDoneMsg:
		p.busy = false
		if msg.err != nil {
			p.log.append("\n" + styleErr.Render("error: "+msg.err.Error()))
		}
		p.log.append("\n\n")
	case tea.KeyPressMsg:
		key := msg.String()
		if key == "ctrl+r" {
			return p.review(m)
		}
		if p.input.Focused() {
			switch key {
			case "esc":
				p.input.Blur()
				return nil
			case "enter":
				return p.send(m)
			case "pgup", "pgdown":
				p.log.scroll(key)
				return nil
			}
			var cmd tea.Cmd
			p.input, cmd = p.input.Update(msg)
			return cmd
		}
		switch key {
		case "i", "enter", "/":
			return p.input.Focus()
		case "R":
			return p.review(m)
		case "c":
			p.log.set("")
		case "x":
			p.about = nil
			p.input.Placeholder = "ask the duck — @path adds a file"
		default:
			p.log.scroll(key)
		}
	}
	return nil
}

func (p *askPane) send(m *Model) tea.Cmd {
	q := strings.TrimSpace(p.input.Value())
	if p.busy || (q == "" && p.about == nil) {
		return nil
	}
	params := rpc.AskParams{Question: q, Files: atFiles(q)}
	shown := q
	if p.about != nil {
		params.About = p.about.ID
		shown = fmt.Sprintf("[about #%d %s] %s", p.about.ID, p.about.Title, q)
		p.about = nil
		p.input.Placeholder = "ask the duck — @path adds a file"
	}
	p.input.Reset()
	p.busy = true
	p.log.follow = true
	p.log.append(styleAccent.Render("you › ") + shown + "\n" + styleTitle.Render("🦆 › "))
	return func() tea.Msg {
		return askDoneMsg{m.s.call("ask", params, nil, "ask")}
	}
}

func (p *askPane) review(m *Model) tea.Cmd {
	if p.busy {
		return nil
	}
	p.busy = true
	p.log.follow = true
	p.log.append(styleAccent.Render("you › ") + "review my uncommitted changes\n" + styleTitle.Render("🦆 › "))
	return func() tea.Msg {
		return askDoneMsg{m.s.call("review", nil, nil, "ask")}
	}
}

// atFiles returns the absolute paths of @path words that name files.
func atFiles(q string) []string {
	var out []string
	for _, w := range strings.Fields(q) {
		if !strings.HasPrefix(w, "@") || len(w) < 2 {
			continue
		}
		path, err := filepath.Abs(strings.TrimRight(w[1:], ",.;:?!"))
		if err != nil {
			continue
		}
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			out = append(out, path)
		}
	}
	return out
}

func (p *askPane) view(m *Model, w, h int) string {
	status := ""
	switch {
	case p.busy:
		status = styleDim.Render("🦆 thinking…")
	case p.about != nil:
		status = styleAccent.Render(fmt.Sprintf("about #%d: %s", p.about.ID, p.about.Title)) + styleDim.Render("  (x drops it)")
	}
	logH := h - 3
	body := p.log.view(w, logH)
	if p.log.content == "" {
		body = styleDim.Render("Ask about your code: the duck sees recent diffs, errors, the active plan and your editor.\nctrl+r reviews the uncommitted diff against the plan.")
		body = fillHeight(body, logH)
	}
	p.input.SetWidth(w - 4)
	return body + "\n" + truncate(status, w) + "\n" + p.input.View()
}
