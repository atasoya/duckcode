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
	input   textinput.Model
	log     logView
	busy    bool
	running bool // busy with a `!command`, not a question
	about   *rpc.Item
	conv    int // conversation being continued; 0 until the first answer
}

type (
	askDoneMsg struct {
		conv int
		err  error
	}
	runDoneMsg struct {
		code int
		err  error
	}
	// continueMsg opens a past conversation in the Ask tab.
	continueMsg struct{ conv rpc.Conversation }
)

func newAsk() *askPane {
	ti := textinput.New()
	ti.Prompt = "› "
	ti.Placeholder = askPlaceholder
	p := &askPane{input: ti, log: newLogView()}
	p.input.Focus()
	return p
}

const askPlaceholder = "ask the duck — @path adds a file — !cmd runs a command"

func (p *askPane) typing() bool { return p.input.Focused() }

func (p *askPane) help() string {
	if p.typing() {
		return "enter send  ·  !cmd run a shell command  ·  ctrl+r review diff  ·  ctrl+n new conversation  ·  pgup/pgdn scroll  ·  esc leave input"
	}
	return "i/enter type  ·  R review diff  ·  N new conversation  ·  j/k scroll  ·  x drop about"
}

func (p *askPane) update(m *Model, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tabEnterMsg:
		return p.input.Focus()
	case tea.PasteMsg:
		return pasteInto(&p.input, msg)
	case runDoneMsg:
		p.busy, p.running = false, false
		if msg.err != nil {
			p.log.append("\n" + styleErr.Render("error: "+msg.err.Error()))
		} else if msg.code != 0 {
			p.log.append(styleErr.Render(fmt.Sprintf("exit %d", msg.code)))
		}
		p.log.append("\n\n")
	case askAboutMsg:
		it := msg.item
		p.about = &it
		p.input.Placeholder = "question about this comment (enter alone: tell me more)"
		return p.input.Focus()
	case deltaMsg:
		if msg.dest == "ask" {
			p.log.append(msg.text)
		}
	case continueMsg:
		if p.busy {
			return flash("wait for the current answer first", true)
		}
		p.conv = msg.conv.ID
		p.log.follow = true
		p.log.set(renderTurns(msg.conv.Turns))
		return p.input.Focus()
	case askDoneMsg:
		p.busy = false
		if msg.conv != 0 {
			p.conv = msg.conv
		}
		if msg.err != nil {
			p.log.append("\n" + styleErr.Render("error: "+msg.err.Error()))
		}
		p.log.append("\n\n")
	case tea.KeyPressMsg:
		key := msg.String()
		switch key {
		case "ctrl+r":
			return p.review(m)
		case "ctrl+n":
			return p.newConversation()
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
		case "c", "N":
			return p.newConversation()
		case "x":
			p.about = nil
			p.input.Placeholder = askPlaceholder
		default:
			p.log.scroll(key)
		}
	}
	return nil
}

func (p *askPane) send(m *Model) tea.Cmd {
	q := strings.TrimSpace(p.input.Value())
	if strings.HasPrefix(q, "!") {
		return p.run(m, strings.TrimSpace(q[1:]))
	}
	if p.busy || (q == "" && p.about == nil) {
		return nil
	}
	params := rpc.AskParams{Question: q, Files: atFiles(q), Conversation: p.conv}
	shown := q
	if p.about != nil {
		params.About = p.about.ID
		shown = fmt.Sprintf("[about #%d %s] %s", p.about.ID, p.about.Title, q)
		p.about = nil
		p.input.Placeholder = askPlaceholder
	}
	p.input.Reset()
	p.busy = true
	p.log.follow = true
	p.log.append(styleAccent.Render("you › ") + shown + "\n" + styleTitle.Render("🦆 › "))
	return func() tea.Msg {
		var res rpc.AskResult
		err := m.s.call("ask", params, &res, "ask")
		return askDoneMsg{res.Conversation, err}
	}
}

// run executes a `!command` in the repo. Its output streams here, and the
// daemon keeps it for the duck, as it keeps a watched command's output.
func (p *askPane) run(m *Model, command string) tea.Cmd {
	if p.busy || command == "" {
		return nil
	}
	p.input.Reset()
	p.busy, p.running = true, true
	p.log.follow = true
	p.log.append(styleAccent.Render("$ ") + command + "\n")
	return func() tea.Msg {
		var res rpc.RunResult
		err := m.s.call("run", rpc.RunParams{Command: command}, &res, "ask")
		return runDoneMsg{res.Code, err}
	}
}

func (p *askPane) review(m *Model) tea.Cmd {
	if p.busy {
		return nil
	}
	p.busy = true
	p.log.follow = true
	p.log.append(styleAccent.Render("you › ") + "review my uncommitted changes\n" + styleTitle.Render("🦆 › "))
	params := rpc.ReviewParams{Conversation: p.conv}
	return func() tea.Msg {
		var res rpc.AskResult
		err := m.s.call("review", params, &res, "ask")
		return askDoneMsg{res.Conversation, err}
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
	case p.running:
		status = styleDim.Render("running…")
	case p.busy:
		status = styleDim.Render("🦆 thinking…")
	case p.about != nil:
		status = styleAccent.Render(fmt.Sprintf("about #%d: %s", p.about.ID, p.about.Title)) + styleDim.Render("  (x drops it)")
	case p.conv != 0:
		status = styleDim.Render(fmt.Sprintf("conversation #%d — the duck remembers it · ctrl+n starts a new one", p.conv))
	default:
		status = styleDim.Render("new conversation")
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

func (p *askPane) newConversation() tea.Cmd {
	if p.busy {
		return nil
	}
	p.conv = 0
	p.log.set("")
	return flash("new conversation", false)
}

// renderTurns shows a conversation the way the Ask tab streams one.
func renderTurns(turns []rpc.Turn) string {
	var b strings.Builder
	for _, t := range turns {
		switch {
		case t.Kind == "outcome":
			b.WriteString(styleDim.Render("— "+t.Answer) + "\n\n")
			continue
		case t.Question != "":
			b.WriteString(styleAccent.Render("you › ") + t.Question + "\n")
		}
		b.WriteString(styleTitle.Render("🦆 › ") + t.Answer + "\n\n")
	}
	return b.String()
}
