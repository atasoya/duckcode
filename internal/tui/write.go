package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/atasoya/duckcode/internal/patch"
	"github.com/atasoya/duckcode/internal/rpc"
)

type writeStage int

const (
	writeIdle writeStage = iota
	writeBusy
	writeMenu   // a patch arrived: accept, edit, change or discard it
	writeReview // going through the hunks one by one
)

// writePane asks the duck for a patch and lets the user accept, edit, change
// or discard it. Only accepted hunks are written, and only once that is done.
type writePane struct {
	stage  writeStage
	input  textinput.Model
	about  *rpc.Item
	result string          // summary of the last patch
	params rpc.WriteParams // the last request, so "change" can ask again

	p         rpc.Patch
	order     [][2]int // (file, hunk) in review order
	pos       int
	accepted  [][]bool
	reasons   []string
	rejecting bool // typing a rejection reason into input
	changing  bool // typing what the duck should change
	log       logView
}

type (
	writeTargetMsg struct {
		target string
		start  bool
	}
	writePatchMsg struct {
		p   rpc.Patch
		err error
	}
	hunkEditedMsg struct {
		tmp string
		err error
	}
	writeDoneMsg string
)

const writePlaceholder = `"step 2", "next", or describe the change — @path adds a file`

func newWrite() *writePane {
	ti := textinput.New()
	ti.Prompt = "› "
	ti.Placeholder = writePlaceholder
	return &writePane{input: ti, log: newLogView()}
}

func (p *writePane) typing() bool {
	return p.input.Focused() || p.stage == writeMenu || p.stage == writeReview
}

func (p *writePane) help() string {
	switch {
	case p.rejecting:
		return "enter reject (reason optional)  ·  esc back"
	case p.changing:
		return "enter ask the duck for a new patch  ·  esc back"
	case p.stage == writeMenu:
		return "a accept all  ·  e edit hunk by hunk  ·  c change (tell the duck)  ·  d discard  ·  j/k scroll"
	case p.stage == writeReview:
		return "y accept  ·  n reject  ·  e edit  ·  a accept rest  ·  q stop (reject rest)  ·  j/k scroll"
	case p.input.Focused():
		return "enter propose  ·  esc leave input"
	}
	return "i/enter type a target  ·  n next plan step  ·  x drop about"
}

func (p *writePane) update(m *Model, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tabEnterMsg:
		if p.stage == writeIdle {
			return p.input.Focus()
		}
	case tea.PasteMsg:
		if p.stage == writeIdle || p.rejecting || p.changing {
			return pasteInto(&p.input, msg)
		}
	case writeAboutMsg:
		if p.stage != writeIdle {
			return flash("finish the current patch first", true)
		}
		it := msg.item
		p.about = &it
		p.input.Placeholder = "what to do about it (enter alone: fix it)"
		return p.input.Focus()
	case writeTargetMsg:
		if p.stage != writeIdle {
			return flash("finish the current patch first", true)
		}
		p.input.SetValue(msg.target)
		if msg.start {
			return p.propose(m)
		}
		return p.input.Focus()
	case writePatchMsg:
		if msg.err != nil {
			p.stage = writeIdle
			p.result = styleErr.Render("error: " + msg.err.Error())
			return p.input.Focus()
		}
		return p.startReview(msg.p)
	case writeDoneMsg:
		p.stage = writeIdle
		p.result = string(msg)
		return refresh
	case hunkEditedMsg:
		defer os.Remove(msg.tmp)
		if msg.err != nil {
			return fail(msg.err)
		}
		data, err := os.ReadFile(msg.tmp)
		if err != nil {
			return fail(err)
		}
		fi, hi := p.order[p.pos][0], p.order[p.pos][1]
		p.p.Files[fi].Hunks[hi].NewLines = patch.Lines(string(data))
		p.showHunk()
	case tea.KeyPressMsg:
		switch {
		case p.rejecting:
			return p.rejectKey(m, msg)
		case p.changing:
			return p.changeKey(m, msg)
		case p.stage == writeMenu:
			return p.menuKey(m, msg)
		case p.stage == writeReview:
			return p.reviewKey(m, msg.String())
		case p.input.Focused():
			switch msg.String() {
			case "esc":
				p.input.Blur()
				return nil
			case "enter":
				return p.propose(m)
			}
			var cmd tea.Cmd
			p.input, cmd = p.input.Update(msg)
			return cmd
		case p.stage == writeIdle:
			switch msg.String() {
			case "i", "enter":
				return p.input.Focus()
			case "n":
				p.input.SetValue("next")
				return p.propose(m)
			case "x":
				p.about = nil
				p.input.Placeholder = writePlaceholder
			}
		}
	}
	return nil
}

func (p *writePane) propose(m *Model) tea.Cmd {
	target := strings.TrimSpace(p.input.Value())
	if target == "" && p.about == nil {
		return nil
	}
	params := rpc.WriteParams{Target: target, Files: atFiles(target)}
	if p.about != nil {
		params.About = p.about.ID
	}
	p.params = params
	p.input.Blur()
	p.stage = writeBusy
	p.result = ""
	return func() tea.Msg {
		var pt rpc.Patch
		err := m.s.call("write", params, &pt, "")
		return writePatchMsg{pt, err}
	}
}

func (p *writePane) startReview(pt rpc.Patch) tea.Cmd {
	p.p, p.order, p.pos, p.reasons = pt, nil, 0, nil
	p.accepted = make([][]bool, len(pt.Files))
	for fi, f := range pt.Files {
		p.accepted[fi] = make([]bool, len(f.Hunks))
		for hi := range f.Hunks {
			p.order = append(p.order, [2]int{fi, hi})
		}
	}
	if len(p.order) == 0 {
		p.stage = writeIdle
		p.result = "The duck proposed no changes. " + styleDim.Render(pt.Reason)
		return nil
	}
	p.stage = writeMenu
	p.log.follow = false
	p.log.set(p.fullDiff())
	p.log.vp.GotoTop()
	return nil
}

// fullDiff is every hunk of the patch, for the menu to show.
func (p *writePane) fullDiff() string {
	var b strings.Builder
	for _, f := range p.p.Files {
		for _, h := range f.Hunks {
			b.WriteString(colorDiff(patch.Render(f.Path, h)) + "\n")
		}
	}
	return b.String()
}

// menuKey handles the choice after a patch arrives.
func (p *writePane) menuKey(m *Model, k tea.KeyPressMsg) tea.Cmd {
	switch k.String() {
	case "a":
		for fi := range p.accepted {
			for hi := range p.accepted[fi] {
				p.accepted[fi][hi] = true
			}
		}
		return p.finish(m)
	case "e":
		p.stage = writeReview
		p.showHunk()
	case "c":
		p.changing = true
		p.input.Reset()
		p.input.Placeholder = "what should change? the duck proposes again"
		return p.input.Focus()
	case "d":
		p.reasons = append(p.reasons, "user discarded the patch")
		return p.finish(m)
	default:
		p.log.scroll(k.String())
	}
	return nil
}

// changeKey takes the user's feedback on the whole patch.
func (p *writePane) changeKey(m *Model, k tea.KeyPressMsg) tea.Cmd {
	switch k.String() {
	case "esc":
		p.changing = false
		p.input.Blur()
		return nil
	case "enter":
		feedback := strings.TrimSpace(p.input.Value())
		p.changing = false
		p.input.Reset()
		p.input.Blur()
		p.input.Placeholder = writePlaceholder
		if feedback == "" {
			return nil
		}
		return p.revise(m, feedback)
	}
	var cmd tea.Cmd
	p.input, cmd = p.input.Update(k)
	return cmd
}

// revise rejects the patch with the user's feedback, which the duck sees as a
// rejection reason, and asks again for the same request.
func (p *writePane) revise(m *Model, feedback string) tea.Cmd {
	old, params := p.p, p.params
	p.stage = writeBusy
	p.result = ""
	return func() tea.Msg {
		m.s.call("patch.reject", rpc.RejectParams{ID: old.ID, Reason: feedback}, nil, "")
		var next rpc.Patch
		err := m.s.call("write", params, &next, "")
		return writePatchMsg{next, err}
	}
}

func (p *writePane) showHunk() {
	fi, hi := p.order[p.pos][0], p.order[p.pos][1]
	f := p.p.Files[fi]
	p.log.follow = false
	p.log.set(colorDiff(patch.Render(f.Path, f.Hunks[hi])))
	p.log.vp.GotoTop()
}

func (p *writePane) reviewKey(m *Model, key string) tea.Cmd {
	fi, hi := p.order[p.pos][0], p.order[p.pos][1]
	switch key {
	case "y":
		p.accepted[fi][hi] = true
		return p.next(m)
	case "n":
		p.rejecting = true
		p.input.Reset()
		p.input.Placeholder = "why? (optional, helps the duck)"
		return p.input.Focus()
	case "a":
		for _, o := range p.order[p.pos:] {
			p.accepted[o[0]][o[1]] = true
		}
		return p.finish(m)
	case "q", "esc":
		p.reasons = append(p.reasons, "user stopped reviewing")
		return p.finish(m)
	case "e":
		f := p.p.Files[fi]
		tmp, err := os.CreateTemp("", "duck-hunk-*"+filepath.Ext(f.Path))
		if err != nil {
			return fail(err)
		}
		tmp.WriteString(strings.Join(f.Hunks[hi].NewLines, "\n") + "\n")
		tmp.Close()
		name := tmp.Name()
		return editor(name, 0, func(err error) tea.Msg { return hunkEditedMsg{name, err} })
	default:
		p.log.scroll(key)
	}
	return nil
}

func (p *writePane) rejectKey(m *Model, k tea.KeyPressMsg) tea.Cmd {
	switch k.String() {
	case "esc":
		p.rejecting = false
		p.input.Blur()
		return nil
	case "enter":
		fi, hi := p.order[p.pos][0], p.order[p.pos][1]
		if r := strings.TrimSpace(p.input.Value()); r != "" {
			f := p.p.Files[fi]
			p.reasons = append(p.reasons, fmt.Sprintf("%s:%d: %s", f.Path, f.Hunks[hi].Start, r))
		}
		p.rejecting = false
		p.input.Reset()
		p.input.Blur()
		p.input.Placeholder = writePlaceholder
		return p.next(m)
	}
	var cmd tea.Cmd
	p.input, cmd = p.input.Update(k)
	return cmd
}

func (p *writePane) next(m *Model) tea.Cmd {
	p.pos++
	if p.pos >= len(p.order) {
		return p.finish(m)
	}
	p.showHunk()
	return nil
}

// finish applies the accepted hunks. This is the only place the TUI writes
// source files.
func (p *writePane) finish(m *Model) tea.Cmd {
	p.stage = writeBusy
	p.input.Placeholder = writePlaceholder
	p.about = nil
	pt, accepted, reasons := p.p, p.accepted, p.reasons
	return func() tea.Msg {
		if len(reasons) > 0 {
			m.s.call("patch.reject", rpc.RejectParams{ID: pt.ID, Reason: strings.Join(reasons, "; ")}, nil, "")
		}
		writes, refused, err := patch.Prepare(m.s.root, pt, accepted)
		if err != nil {
			return writeDoneMsg(styleErr.Render("error: " + err.Error()))
		}
		if len(writes) > 0 {
			// Tell the daemon first, so it doesn't review its own patch as an edit.
			applied := patch.Applied(writes)
			applied.ID = pt.ID
			m.s.call("patch.applied", applied, nil, "")
		}
		var out []string
		for _, w := range writes {
			if err := w.Save(); err != nil {
				refused = append(refused, fmt.Sprintf("%s: %v", m.rel(w.Path), err))
				continue
			}
			out = append(out, styleOK.Render("applied ")+m.rel(w.Path))
		}
		if len(out) == 0 && len(refused) == 0 {
			out = append(out, "Nothing applied.")
		}
		for _, r := range refused {
			out = append(out, styleErr.Render("refused ")+r)
		}
		return writeDoneMsg(strings.Join(out, "\n"))
	}
}

func (p *writePane) view(m *Model, w, h int) string {
	switch p.stage {
	case writeBusy:
		return styleAccent.Render("🦆 working…") + styleDim.Render("  the patch arrives whole; nothing is written until you accept it")
	case writeMenu:
		return p.menuView(w, h)
	case writeReview:
		fi, hi := p.order[p.pos][0], p.order[p.pos][1]
		f := p.p.Files[fi]
		head := wrap(styleBold.Render("Reason: ")+p.p.Reason, w)
		prog := fmt.Sprintf("hunk %d/%d  ·  %s (%d/%d)", p.pos+1, len(p.order), f.Path, hi+1, len(f.Hunks))
		decided := fmt.Sprintf("  ·  %d accepted", countAccepted(p.accepted))
		foot := ""
		if p.rejecting {
			p.input.SetWidth(w - 4)
			foot = "\n" + p.input.View()
		}
		bodyH := h - countLines(head) - 2 - countLines(foot)
		return head + "\n" + styleAccent.Render(prog) + styleDim.Render(decided) + "\n" + p.log.view(w, bodyH) + foot
	}
	var b strings.Builder
	b.WriteString(styleBold.Render("Write") + styleDim.Render("  the duck proposes a patch or a scaffold with holes; you accept, reject or edit each hunk") + "\n\n")
	if p.about != nil {
		b.WriteString(styleAccent.Render(fmt.Sprintf("about #%d: %s", p.about.ID, p.about.Title)) + styleDim.Render("  (x drops it)") + "\n")
	}
	p.input.SetWidth(w - 4)
	b.WriteString(p.input.View() + "\n\n")
	if p.result != "" {
		b.WriteString(p.result + "\n")
	}
	return b.String()
}

// menuView shows the whole patch with the choices under it.
func (p *writePane) menuView(w, h int) string {
	hunks := 0
	for _, f := range p.p.Files {
		hunks += len(f.Hunks)
	}
	head := wrap(styleBold.Render("Reason: ")+p.p.Reason, w)
	key := func(k, label string) string { return styleBold.Render(k) + " " + label }
	foot := styleAccent.Render(fmt.Sprintf("%d hunks in %d files", hunks, len(p.p.Files))) + "\n" +
		key("a", "accept all") + "   " + key("e", "edit hunk by hunk") + "   " +
		key("c", "change (tell the duck)") + "   " + key("d", "discard")
	if p.changing {
		p.input.SetWidth(w - 4)
		foot += "\n" + p.input.View()
	}
	bodyH := h - countLines(head) - countLines(foot)
	return head + "\n" + p.log.view(w, bodyH) + "\n" + foot
}

func countAccepted(a [][]bool) int {
	n := 0
	for _, f := range a {
		for _, ok := range f {
			if ok {
				n++
			}
		}
	}
	return n
}
