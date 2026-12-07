package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/atasoya/duckcode/internal/plan"
	"github.com/atasoya/duckcode/internal/rpc"
)

type planMode int

const (
	planList   planMode = iota
	planDetail          // one plan, with a step cursor
	planGoal            // typing the goal of a new plan
	planAnswer          // answering the duck's questions
	planDraft           // a draft or revision, not yet saved
)

type plansPane struct {
	root   string
	mode   planMode
	plans  []plan.Plan
	cursor int
	scroll scroller

	// planDetail
	path   string
	step   int // index into the plan's steps
	dscrol scroller

	// planGoal, planAnswer, planDraft
	input     textinput.Model
	goal      string
	files     []string
	questions []string
	answers   []rpc.QA
	draft     string // plan text under discussion
	draftPath string // where it will be saved
	reply     string // the duck's last answer to push-back
	log       logView
	busy      string // what the duck is doing, "" when idle
	conv      int    // this planning session's history entry
}

type (
	planQuestionsMsg struct {
		qs   []string
		conv int
		err  error
	}
	planDraftMsg struct {
		res rpc.PlanResult
		err error
	}
	planReviseMsg struct {
		res rpc.PlanResult
		err error
	}
)

func newPlans() *plansPane {
	ti := textinput.New()
	ti.Prompt = "› "
	return &plansPane{input: ti, log: newLogView()}
}

func (p *plansPane) typing() bool { return p.input.Focused() }

func (p *plansPane) help() string {
	if p.typing() {
		return "enter send  ·  esc leave input"
	}
	switch p.mode {
	case planDetail:
		return "j/k step  ·  x tick/untick  ·  o owner  ·  w write step  ·  r revise  ·  a make active  ·  e edit  ·  esc back"
	case planDraft:
		return "r push back  ·  s save  ·  j/k scroll  ·  esc discard"
	case planGoal, planAnswer:
		return "i type  ·  esc cancel"
	}
	return "j/k move  ·  enter open  ·  n new plan  ·  a make active  ·  e edit  ·  D delete  ·  r reload"
}

func (p *plansPane) load() {
	p.plans = plan.List(p.root)
	if p.cursor >= len(p.plans) {
		p.cursor = max(0, len(p.plans)-1)
	}
}

func (p *plansPane) current() (plan.Plan, bool) {
	if p.cursor < len(p.plans) {
		return p.plans[p.cursor], true
	}
	return plan.Plan{}, false
}

func (p *plansPane) update(m *Model, msg tea.Msg) tea.Cmd {
	p.root = m.s.root
	switch msg := msg.(type) {
	case tea.PasteMsg:
		if p.input.Focused() {
			return pasteInto(&p.input, msg)
		}
	case refreshMsg, tabEnterMsg:
		p.load()
		return nil
	case deltaMsg:
		if msg.dest == "plan" {
			p.log.append(msg.text)
		}
		return nil
	case planQuestionsMsg:
		p.busy = ""
		if msg.err != nil {
			p.mode = planList
			return fail(msg.err)
		}
		p.questions, p.conv = msg.qs, msg.conv
		if len(p.questions) == 0 {
			return p.draftPlan(m)
		}
		p.mode = planAnswer
		p.input.Reset()
		p.input.Placeholder = "your answer"
		return p.input.Focus()
	case planDraftMsg:
		p.busy = ""
		if msg.err != nil {
			p.mode = planList
			return fail(msg.err)
		}
		p.draft, p.draftPath, p.reply, p.conv = msg.res.Plan, msg.res.Path, "", msg.res.Conversation
		p.log.follow = false
		p.log.set(p.draft)
		p.log.vp.GotoTop()
		return nil
	case planReviseMsg:
		p.busy = ""
		if msg.err != nil {
			return fail(msg.err)
		}
		p.reply, p.conv = msg.res.Reply, msg.res.Conversation
		if msg.res.Plan != p.draft {
			p.draft = msg.res.Plan
			p.log.set(p.draft)
		}
		return nil
	case tea.KeyPressMsg:
		if p.busy != "" {
			return nil
		}
		if p.input.Focused() {
			return p.inputKey(m, msg)
		}
		switch p.mode {
		case planList:
			return p.listKey(m, msg.String())
		case planDetail:
			return p.detailKey(m, msg.String())
		case planDraft:
			return p.draftKey(m, msg.String())
		case planGoal, planAnswer:
			switch msg.String() {
			case "i", "enter":
				return p.input.Focus()
			case "esc":
				p.mode = planList
			}
		}
	}
	return nil
}

func (p *plansPane) listKey(m *Model, key string) tea.Cmd {
	cur, ok := p.current()
	switch key {
	case "j", "down":
		if p.cursor < len(p.plans)-1 {
			p.cursor++
		}
	case "k", "up":
		if p.cursor > 0 {
			p.cursor--
		}
	case "r":
		p.load()
	case "enter", "l":
		if ok {
			p.mode, p.path, p.step = planDetail, cur.Path, 0
		}
	case "n":
		p.mode = planGoal
		p.input.Reset()
		p.input.Placeholder = "what do you want to build? (@path adds a file)"
		return p.input.Focus()
	case "a":
		if ok {
			return p.activate(m, cur.Path)
		}
	case "e":
		if ok {
			return p.edit(cur.Path)
		}
	case "D":
		if ok {
			path := cur.Path
			return confirmThen(fmt.Sprintf("Delete %s? This cannot be undone.", m.rel(path)), func() tea.Cmd {
				if err := os.Remove(path); err != nil {
					return fail(err)
				}
				p.load()
				return tea.Batch(refresh, flash("deleted "+m.rel(path), false))
			})
		}
	}
	return nil
}

func (p *plansPane) open() (plan.Plan, error) {
	data, err := os.ReadFile(p.path)
	if err != nil {
		return plan.Plan{}, err
	}
	return plan.Parse(string(data)), nil
}

func (p *plansPane) detailKey(m *Model, key string) tea.Cmd {
	pl, err := p.open()
	if err != nil {
		p.mode = planList
		return fail(err)
	}
	var st plan.Step
	hasStep := p.step < len(pl.Steps)
	if hasStep {
		st = pl.Steps[p.step]
	}
	switch key {
	case "esc", "h", "backspace":
		p.mode = planList
		p.load()
	case "j", "down":
		if p.step < len(pl.Steps)-1 {
			p.step++
		}
	case "k", "up":
		if p.step > 0 {
			p.step--
		}
	case "x", "space", " ":
		if hasStep {
			return p.rewrite(pl, func(t string) (string, error) { return plan.SetDone(t, st.Num, !st.Done) })
		}
	case "o":
		if hasStep {
			next := plan.Owners[0]
			for i, o := range plan.Owners {
				if o == st.Owner {
					next = plan.Owners[(i+1)%len(plan.Owners)]
				}
			}
			return p.rewrite(pl, func(t string) (string, error) { return plan.SetOwner(t, st.Num, next) })
		}
	case "w":
		if hasStep {
			if pl.Status != "active" {
				return flash("duck writes steps of the active plan only — press a to make this one active", true)
			}
			target := fmt.Sprintf("step %d", st.Num)
			return tea.Batch(gotoTab(tabWrite), func() tea.Msg { return writeTargetMsg{target, true} })
		}
	case "r":
		p.mode = planDraft
		p.draft, p.draftPath, p.reply, p.conv = pl.Text, p.path, "", 0
		p.log.follow = false
		p.log.set(p.draft)
		p.input.Reset()
		p.input.Placeholder = "push back or ask for changes"
		return p.input.Focus()
	case "a":
		return p.activate(m, p.path)
	case "e":
		return p.edit(p.path)
	}
	return nil
}

func (p *plansPane) rewrite(pl plan.Plan, edit func(string) (string, error)) tea.Cmd {
	out, err := edit(pl.Text)
	if err != nil {
		return fail(err)
	}
	if err := os.WriteFile(p.path, []byte(out), 0o644); err != nil {
		return fail(err)
	}
	return refresh
}

func (p *plansPane) activate(m *Model, path string) tea.Cmd {
	data, err := os.ReadFile(path)
	if err != nil {
		return fail(err)
	}
	if err := plan.Save(m.s.root, path, string(data)); err != nil {
		return fail(err)
	}
	return tea.Batch(refresh, flash(m.rel(path)+" is now the active plan", false))
}

func (p *plansPane) edit(path string) tea.Cmd {
	return editor(path, 0, func(err error) tea.Msg {
		if err != nil {
			return flashMsg{err.Error(), true}
		}
		return refreshMsg{}
	})
}

func (p *plansPane) inputKey(m *Model, k tea.KeyPressMsg) tea.Cmd {
	switch k.String() {
	case "esc":
		p.input.Blur()
		return nil
	case "enter":
		text := strings.TrimSpace(p.input.Value())
		switch p.mode {
		case planGoal:
			if text == "" {
				return nil
			}
			p.goal, p.files, p.answers = text, atFiles(text), nil
			p.input.Blur()
			p.busy = "thinking about what to ask…"
			params := rpc.PlanQuestionsParams{Goal: p.goal, Files: p.files}
			return func() tea.Msg {
				var res rpc.PlanQuestionsResult
				err := m.s.call("plan.questions", params, &res, "")
				return planQuestionsMsg{res.Questions, res.Conversation, err}
			}
		case planAnswer:
			p.answers = append(p.answers, rpc.QA{Q: p.questions[len(p.answers)], A: text})
			p.input.Reset()
			if len(p.answers) < len(p.questions) {
				return nil
			}
			p.input.Blur()
			return p.draftPlan(m)
		case planDraft:
			if text == "" {
				return nil
			}
			p.input.Reset()
			p.input.Blur()
			p.busy = "revising…"
			p.reply = ""
			params := rpc.PlanReviseParams{Text: p.draft, Feedback: text, Conversation: p.conv}
			return func() tea.Msg {
				var res rpc.PlanResult
				err := m.s.call("plan.revise", params, &res, "")
				return planReviseMsg{res, err}
			}
		}
		return nil
	}
	var cmd tea.Cmd
	p.input, cmd = p.input.Update(k)
	return cmd
}

func (p *plansPane) draftPlan(m *Model) tea.Cmd {
	p.mode = planDraft
	p.busy = "drafting the plan…"
	p.log.follow = true
	p.log.set("")
	params := rpc.PlanDraftParams{Goal: p.goal, Answers: p.answers, Files: p.files, Conversation: p.conv}
	return func() tea.Msg {
		var res rpc.PlanResult
		err := m.s.call("plan.draft", params, &res, "plan")
		return planDraftMsg{res, err}
	}
}

func (p *plansPane) draftKey(m *Model, key string) tea.Cmd {
	switch key {
	case "r", "enter":
		p.input.Placeholder = "push back or ask for changes"
		return p.input.Focus()
	case "s":
		save := func() tea.Cmd {
			if err := plan.Save(m.s.root, p.draftPath, p.draft); err != nil {
				return fail(err)
			}
			p.mode, p.path, p.step = planDetail, p.draftPath, 0
			p.load()
			return tea.Batch(refresh, flash("saved "+m.rel(p.draftPath)+" — it's yours; edit it any time", false))
		}
		if old, _ := plan.Active(m.s.root); old != "" && old != p.draftPath {
			return confirmThen(fmt.Sprintf("%s is the active plan. Mark it done and make this one active?", m.rel(old)), save)
		}
		return save()
	case "esc":
		return confirmThen("Discard this draft?", func() tea.Cmd {
			if p.draftPath == p.path && p.path != "" {
				p.mode = planDetail
			} else {
				p.mode = planList
			}
			return nil
		})
	default:
		p.log.scroll(key)
	}
	return nil
}

func (p *plansPane) view(m *Model, w, h int) string {
	switch p.mode {
	case planDetail:
		return p.detailView(m, w, h)
	case planGoal:
		return styleBold.Render("New plan") + "\n\n" + p.inputView(w) + "\n\n" +
			styleDim.Render(p.busyLine("The duck asks 2–4 questions, drafts a plan, then takes push-back before saving."))
	case planAnswer:
		var b strings.Builder
		fmt.Fprintf(&b, "%s %s\n\n", styleBold.Render("Goal:"), p.goal)
		for i, q := range p.questions {
			fmt.Fprintf(&b, "%s %s\n", styleAccent.Render(fmt.Sprintf("%d.", i+1)), wrap(q, w-4))
			if i < len(p.answers) {
				fmt.Fprintf(&b, "   %s\n\n", styleDim.Render(p.answers[i].A))
			} else if i == len(p.answers) {
				b.WriteString("   " + p.inputView(w-3) + "\n\n")
				break
			}
		}
		return b.String()
	case planDraft:
		head := styleBold.Render("Draft") + "  " + styleDim.Render(m.rel(p.draftPath))
		if p.busy != "" {
			head += "  " + styleAccent.Render("🦆 "+p.busy)
		}
		reply := ""
		if p.reply != "" {
			reply = wrap(styleAccent.Render("🦆 ")+p.reply, w)
			if lines := strings.Split(reply, "\n"); len(lines) > 6 {
				reply = strings.Join(lines[:6], "\n") + "…"
			}
		}
		footer := ""
		if p.input.Focused() {
			footer = p.inputView(w)
		}
		logH := h - 2 - countLines(reply) - countLines(footer)
		parts := []string{head, p.log.view(w, logH)}
		if reply != "" {
			parts = append(parts, reply)
		}
		if footer != "" {
			parts = append(parts, footer)
		}
		return strings.Join(parts, "\n")
	}
	return p.listView(m, w, h)
}

func (p *plansPane) busyLine(def string) string {
	if p.busy != "" {
		return "🦆 " + p.busy
	}
	return def
}

func (p *plansPane) inputView(w int) string {
	p.input.SetWidth(w - 4)
	return p.input.View()
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

func (p *plansPane) listView(m *Model, w, h int) string {
	if len(p.plans) == 0 {
		return "No plans yet. Press " + styleAccent.Render("n") + " to plan a feature with the duck."
	}
	var lines []string
	for i, pl := range p.plans {
		done := 0
		for _, s := range pl.Steps {
			if s.Done {
				done++
			}
		}
		status := styleDim.Render(fmt.Sprintf("%-7s", pl.Status))
		if pl.Status == "active" {
			status = styleOK.Render("active ")
		}
		marker, title := "  ", pl.Title
		if i == p.cursor {
			marker, title = styleAccent.Render("▸ "), styleBold.Render(title)
		}
		lines = append(lines, truncate(fmt.Sprintf("%s%s %s  %s  %s", marker, status, title,
			styleDim.Render(fmt.Sprintf("%d/%d", done, len(pl.Steps))), styleDim.Render(filepath.Base(pl.Path))), w))
	}
	return p.scroll.clip(lines, p.cursor, p.cursor, h)
}

func (p *plansPane) detailView(m *Model, w, h int) string {
	pl, err := p.open()
	if err != nil {
		return styleErr.Render(err.Error())
	}
	if p.step >= len(pl.Steps) {
		p.step = max(0, len(pl.Steps)-1)
	}
	stepAt := map[int]plan.Step{}
	for _, s := range pl.Steps {
		stepAt[s.Line] = s
	}
	sel := -1
	if p.step < len(pl.Steps) {
		sel = pl.Steps[p.step].Line
	}
	var lines []string
	from, to := 0, 0
	for i, l := range strings.Split(strings.TrimRight(pl.Text, "\n"), "\n") {
		s, isStep := stepAt[i]
		switch {
		case isStep:
			box := "[ ]"
			if s.Done {
				box = styleOK.Render("[x]")
			}
			owner := ""
			if s.Owner != "" {
				owner = styleCyan.Render(" — " + s.Owner)
			}
			text := s.Text
			if s.Done {
				text = styleDim.Render(text)
			}
			l = fmt.Sprintf("%s %d. %s%s", box, s.Num, text, owner)
			if i == sel {
				l = styleAccent.Render("▸ ") + l
			} else {
				l = "  " + l
			}
		case strings.HasPrefix(l, "#"):
			l = styleTitle.Render(l)
		}
		wrapped := strings.Split(wrap(l, w), "\n")
		if i == sel {
			from = len(lines)
			to = from + len(wrapped) - 1
		}
		lines = append(lines, wrapped...)
	}
	if p.step == len(pl.Steps)-1 {
		to = len(lines) - 1 // the last step also shows the plan's tail
	}
	head := styleDim.Render(m.rel(p.path))
	return head + "\n" + p.dscrol.clip(lines, from, to, h-1)
}
