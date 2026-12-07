package tui

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/atasoya/duckcode/internal/rpc"
)

// systemPane manages the daemon and the repo's duck setup: status, the
// daemon log, stop and restart, DUCK.md and removing .duck/.
type systemPane struct {
	log     logView
	initing bool // showing a DUCK.md draft instead of the log
	busy    string
}

type (
	logMsg          string
	daemonStopped   struct{ err error }
	daemonRestarted struct{ err error }
	initDoneMsg     struct {
		content string
		err     error
	}
)

const logTail = 64 << 10

func newSystem() *systemPane { return &systemPane{log: newLogView()} }

func (p *systemPane) typing() bool { return false }

func (p *systemPane) help() string {
	if p.initing {
		return "j/k scroll  ·  esc back to log"
	}
	return "l reload log  ·  j/k scroll  ·  S stop  ·  R restart  ·  i init DUCK.md  ·  X remove .duck/"
}

func (p *systemPane) readLog(m *Model) tea.Cmd {
	path := filepath.Join(m.s.root, ".duck", "daemon.log")
	return func() tea.Msg {
		f, err := os.Open(path)
		if err != nil {
			return logMsg(styleDim.Render("no daemon log yet"))
		}
		defer f.Close()
		if info, err := f.Stat(); err == nil && info.Size() > logTail {
			f.Seek(-logTail, io.SeekEnd)
		}
		data, _ := io.ReadAll(f)
		return logMsg(strings.TrimRight(string(data), "\n"))
	}
}

func (p *systemPane) update(m *Model, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tabEnterMsg:
		if !p.initing {
			return p.readLog(m)
		}
	case logMsg:
		if !p.initing {
			p.log.follow = true
			p.log.set(string(msg))
		}
	case deltaMsg:
		if msg.dest == "init" {
			p.log.append(msg.text)
		}
	case daemonStopped:
		p.busy = ""
		if msg.err != nil {
			return fail(msg.err)
		}
		return tea.Batch(flash("daemon stopped — any action starts it again", false), p.readLog(m))
	case daemonRestarted:
		p.busy = ""
		if msg.err != nil {
			return fail(msg.err)
		}
		return tea.Batch(flash("daemon restarted", false), p.readLog(m))
	case initDoneMsg:
		p.busy = ""
		if msg.err != nil {
			p.initing = false
			return fail(msg.err)
		}
		path := filepath.Join(m.s.root, "DUCK.md")
		q := "Write DUCK.md?"
		if _, err := os.Stat(path); err == nil {
			q = "Overwrite the existing DUCK.md?"
		}
		return confirmThen(q, func() tea.Cmd {
			if err := os.WriteFile(path, []byte(msg.content), 0o644); err != nil {
				return fail(err)
			}
			return flash("wrote DUCK.md — edit it freely; the duck follows it over its own taste", false)
		})
	case tea.KeyPressMsg:
		if p.busy != "" {
			return nil
		}
		switch msg.String() {
		case "esc":
			if p.initing {
				p.initing = false
				return p.readLog(m)
			}
		case "l":
			p.initing = false
			return p.readLog(m)
		case "S":
			return confirmThen("Stop the daemon? Watchers and editors lose their connection.", func() tea.Cmd {
				p.busy = "stopping…"
				return func() tea.Msg { return daemonStopped{m.s.stop()} }
			})
		case "R":
			p.busy = "restarting…"
			return func() tea.Msg {
				if err := m.s.stop(); err != nil {
					return daemonRestarted{err}
				}
				_, err := m.s.client()
				return daemonRestarted{err}
			}
		case "i":
			p.initing, p.busy = true, "scanning the repo…"
			p.log.follow = true
			p.log.set("")
			return func() tea.Msg {
				var res rpc.InitResult
				err := m.s.call("init", nil, &res, "init")
				return initDoneMsg{res.Content, err}
			}
		case "X":
			dir := filepath.Join(m.s.root, ".duck")
			return confirmThen("Remove .duck/? Its log, state and plans are deleted; your user config stays.", func() tea.Cmd {
				p.busy = "removing…"
				return func() tea.Msg {
					m.s.stop()
					m.s.markRemoved()
					if err := os.RemoveAll(dir); err != nil {
						return flashMsg{err.Error(), true}
					}
					return quitNoteMsg("Removed .duck/. Run `duck init` to set this project up again.")
				}
			})
		default:
			p.log.scroll(msg.String())
		}
	}
	return nil
}

func (p *systemPane) view(m *Model, w, h int) string {
	daemon := styleErr.Render("not connected")
	if m.connected {
		daemon = styleOK.Render("running")
	}
	duckmd := styleDim.Render("missing — press i")
	if _, err := os.Stat(filepath.Join(m.s.root, "DUCK.md")); err == nil {
		duckmd = "present"
	}
	plan := m.status.Plan
	if plan == "" {
		plan = styleDim.Render("none")
	}
	info := []string{
		fmt.Sprintf("repo     %s", m.s.root),
		fmt.Sprintf("daemon   %s   provider %s   volume %s   inbox %d", daemon, orDash(m.status.Provider), orDash(m.volume), len(m.inbox)),
		fmt.Sprintf("plan     %s   DUCK.md %s", plan, duckmd),
	}
	title := styleBold.Render("daemon.log") + styleDim.Render("  (last 64 KiB)")
	if p.initing {
		title = styleBold.Render("DUCK.md draft")
	}
	if p.busy != "" {
		title += "  " + styleAccent.Render("🦆 "+p.busy)
	}
	head := strings.Join(info, "\n") + "\n\n" + title
	return head + "\n" + p.log.view(w, h-countLines(head)-1)
}

func orDash(s string) string {
	if s == "" {
		return styleDim.Render("—")
	}
	return s
}
