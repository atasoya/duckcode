package daemon

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	duckctx "github.com/atasoya/duckcode/internal/context"
	"github.com/atasoya/duckcode/internal/llm"
	"github.com/atasoya/duckcode/internal/patch"
	"github.com/atasoya/duckcode/internal/plan"
	"github.com/atasoya/duckcode/internal/rpc"
	"github.com/atasoya/duckcode/internal/trigger"
)

func (d *Daemon) handle(c *conn, req rpc.Request) {
	r := reply{c, req.ID}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	var result any
	var err error
	switch req.Method {
	case "ask":
		result, err = d.ask(ctx, r, req)
	case "review":
		result, err = d.review(ctx, r, req)
	case "run":
		result, err = d.run(ctx, r, req)
	case "plan.questions":
		result, err = d.planQuestions(ctx, req)
	case "plan.draft":
		result, err = d.planDraft(ctx, r, req)
	case "plan.revise":
		result, err = d.planRevise(ctx, r, req)
	case "plan.active":
		path, text := plan.Active(d.root)
		result = rpc.PlanResult{Path: path, Plan: text}
	case "plan.list":
		list := []rpc.PlanInfo{}
		for _, p := range plan.List(d.root) {
			list = append(list, rpc.PlanInfo{Path: p.Path, Title: p.Title, Status: p.Status})
		}
		result = list
	case "write":
		result, err = d.write(ctx, req)
	case "patch.reject":
		var p rpc.RejectParams
		if p, err = decode[rpc.RejectParams](req.Params); err == nil {
			var conv int
			d.query(func() {
				old, ok := d.patches[p.ID]
				if !ok {
					return
				}
				conv = old.Conversation
				// A bare rejection still counts: the duck should not propose
				// the same thing again even without a stated reason.
				rej := old.Reason
				if p.Reason != "" {
					rej = fmt.Sprintf("%q — %s", old.Reason, p.Reason)
				}
				d.store.AddRejection(rej)
			})
			if conv != 0 {
				answer := "Rejected."
				if p.Reason != "" {
					answer = "Rejected: " + p.Reason
				}
				d.note(conv, rpc.Turn{Kind: "outcome", Answer: answer})
			}
		}
	case "patch.applied":
		var p rpc.AppliedParams
		if p, err = decode[rpc.AppliedParams](req.Params); err == nil {
			var conv int
			var files []string
			d.query(func() {
				for _, f := range p.Files {
					d.store.Expect(d.store.Rel(f.Path), f.Content)
					files = append(files, d.store.Rel(f.Path))
				}
				conv = d.patches[p.ID].Conversation
			})
			if p.ID != 0 && conv != 0 {
				d.note(conv, rpc.Turn{Kind: "outcome", Answer: "Applied: " + strings.Join(files, ", ")})
			}
		}
	case "init":
		result, err = d.init(ctx, r)
	case "inbox.list":
		d.query(func() { result = rpc.InboxResult{Items: d.visible(), Volume: d.volume} })
	case "inbox.dismiss":
		var p rpc.DismissParams
		if p, err = decode[rpc.DismissParams](req.Params); err == nil {
			d.query(func() { err = d.dismiss(p.ID, p.Reason) })
		}
	case "volume":
		var p rpc.VolumeParams
		if p, err = decode[rpc.VolumeParams](req.Params); err == nil {
			if _, ok := volumeRank[p.Level]; !ok {
				err = errors.New("volume must be quiet, normal or chatty")
			} else {
				d.query(func() { d.volume = p.Level; d.broadcast(nil) })
				result = p
			}
		}
	case "subscribe":
		d.query(func() {
			d.subs[c] = req.ID
			r.event("inbox", inboxEvent{InboxResult: rpc.InboxResult{Items: d.visible(), Volume: d.volume}})
		})
		return // stays open until the connection closes
	case "history.list":
		result = d.history.List()
	case "history.get":
		var p rpc.HistoryParams
		if p, err = decode[rpc.HistoryParams](req.Params); err == nil {
			result, err = d.history.Get(p.ID)
		}
	case "history.delete":
		var p rpc.HistoryParams
		if p, err = decode[rpc.HistoryParams](req.Params); err == nil {
			err = d.history.Delete(p.ID)
		}
	case "holes":
		result = d.holes()
	case "status":
		result = d.status()
	case "stop":
		r.done(nil, nil)
		d.shutdown()
		return
	default:
		err = fmt.Errorf("unknown method %q", req.Method)
	}
	r.done(result, err)
}

func (d *Daemon) status() rpc.StatusResult {
	s := rpc.StatusResult{Root: d.root}
	if cfg, err := llm.LoadConfig(); err == nil {
		s.Provider = cfg.Default
	}
	if path, _ := plan.Active(d.root); path != "" {
		s.Plan, _ = filepath.Rel(d.root, path)
	}
	d.query(func() { s.Volume = d.volume; s.Inbox = len(d.visible()) })
	return s
}

// snapshot takes what the pipeline knows, plus the inbox item a request is about.
func (d *Daemon) snapshot(about int) (duckctx.Snapshot, []rpc.Item, *rpc.Item) {
	var snap duckctx.Snapshot
	var inbox []rpc.Item
	var item *rpc.Item
	d.query(func() {
		snap = d.store.Snap()
		inbox = append([]rpc.Item(nil), d.inbox...)
		for _, it := range d.inbox {
			if it.ID == about {
				it := it
				item = &it
			}
		}
	})
	return snap, inbox, item
}

func (d *Daemon) ask(ctx context.Context, r reply, req rpc.Request) (any, error) {
	p, err := decode[rpc.AskParams](req.Params)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.Question) == "" && p.About == 0 {
		return nil, errors.New("ask needs a question")
	}
	client, cfg, err := d.client()
	if err != nil {
		return nil, err
	}
	snap, inbox, about := d.snapshot(p.About)
	if p.About != 0 && about == nil {
		return nil, fmt.Errorf("no inbox item %d", p.About)
	}
	conv, err := d.thread(p.Conversation)
	if err != nil {
		return nil, err
	}
	q := p.Question
	if q == "" {
		q = "Tell me more about this comment: what's going on and what should I check?"
	}
	files := p.Files
	if about != nil && about.File != "" {
		files = append(files, about.File)
	}
	user := d.brief(snap, inbox, briefOpts{selection: p.Selection, files: files, about: about, thread: conv.Turns}) + "\n# Question\n\n" + duckctx.Redact(q)
	answer, err := client.Stream(ctx, llm.Review, d.system(cfg, "ask", nil), user, r.delta)
	if err != nil {
		return nil, err
	}
	shown := q
	if about != nil {
		shown = strings.TrimSpace(fmt.Sprintf("[about #%d %s] %s", about.ID, about.Title, p.Question))
	}
	id, err := d.record(conv.ID, "ask", shown, rpc.Turn{Kind: "ask", Question: shown, Answer: answer})
	return rpc.AskResult{Answer: answer, Conversation: id}, err
}

// run executes a command the user typed in the TUI, in the repo root. It goes
// through the same store path as a watched command (`duck watch`), so the
// duck sees the output and any failure on its next answer. The duck itself
// still never runs anything; only the user's own request does.
func (d *Daemon) run(ctx context.Context, r reply, req rpc.Request) (any, error) {
	p, err := decode[rpc.RunParams](req.Params)
	if err != nil {
		return nil, err
	}
	command := strings.TrimSpace(p.Command)
	if command == "" {
		return nil, errors.New("run needs a command")
	}
	d.do(func() {
		d.store.StartCommand(command)
		d.errs.Reset()
	})
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.Dir = d.root // stdin stays nil: a command that waits for input gets EOF
	out := chunkWriter(func(s string) {
		r.delta(s)
		d.do(func() { d.onOutput(s) })
	})
	cmd.Stdout, cmd.Stderr = out, out
	code := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return nil, err // never started, or killed by the timeout
		}
		code = exit.ExitCode()
	}
	d.do(func() { d.onExit(command, code) })
	return rpc.RunResult{Code: code}, nil
}

// chunkWriter passes each write to a function; exec calls it from one goroutine.
type chunkWriter func(string)

func (w chunkWriter) Write(p []byte) (int, error) {
	w(string(p))
	return len(p), nil
}

// thread loads the conversation a request continues; id 0 is a new one.
func (d *Daemon) thread(id int) (rpc.Conversation, error) {
	if id == 0 {
		return rpc.Conversation{}, nil
	}
	return d.history.Get(id)
}

// record appends t to conversation id, or starts a conversation of kind
// titled title when id is 0. It returns the conversation's id.
func (d *Daemon) record(id int, kind, title string, t rpc.Turn) (int, error) {
	if id != 0 {
		_, err := d.history.Append(id, t)
		return id, err
	}
	c, err := d.history.Start(kind, title, t)
	return c.ID, err
}

// note records an outcome; history is a record, so a failure is only logged.
func (d *Daemon) note(id int, t rpc.Turn) {
	if _, err := d.history.Append(id, t); err != nil {
		log.Printf("history: %v", err)
	}
}

func (d *Daemon) review(ctx context.Context, r reply, req rpc.Request) (any, error) {
	var p rpc.ReviewParams
	if len(req.Params) > 0 && string(req.Params) != "null" {
		var err error
		if p, err = decode[rpc.ReviewParams](req.Params); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(duckctx.WorkingDiff(d.root)) == "" {
		r.delta("Nothing uncommitted to review.\n")
		return rpc.AskResult{Conversation: p.Conversation}, nil
	}
	client, cfg, err := d.client()
	if err != nil {
		return nil, err
	}
	conv, err := d.thread(p.Conversation)
	if err != nil {
		return nil, err
	}
	const q = "Review my uncommitted changes."
	snap, inbox, _ := d.snapshot(0)
	user := d.brief(snap, inbox, briefOpts{diff: true, thread: conv.Turns}) + "\n# Request\n\n" + q
	out, err := client.Stream(ctx, llm.Review, d.system(cfg, "review", nil), user, r.delta)
	if err != nil {
		return nil, err
	}
	id, err := d.record(conv.ID, "ask", "Review of uncommitted changes", rpc.Turn{Kind: "review", Question: q, Answer: out})
	return rpc.AskResult{Answer: out, Conversation: id}, err
}

func (d *Daemon) planContext(files []string) string {
	var s section
	s.add("Repo map", duckctx.RepoMap(d.root))
	s.add("Files the user named", d.fileContents(files, 40000))
	snap, _, _ := d.snapshot(0)
	if len(snap.Open) > 0 {
		s.add("Files open in the editor", d.fileContents(snap.Open, 40000))
	}
	return s.String()
}

func (d *Daemon) planQuestions(ctx context.Context, req rpc.Request) (any, error) {
	p, err := decode[rpc.PlanQuestionsParams](req.Params)
	if err != nil {
		return nil, err
	}
	client, cfg, err := d.client()
	if err != nil {
		return nil, err
	}
	user := d.planContext(p.Files) + "\n# Goal\n\n" + duckctx.Redact(p.Goal)
	out, err := client.Stream(ctx, llm.Review, d.system(cfg, "plan_questions", nil), user, nil)
	if err != nil {
		return nil, err
	}
	var qs []string
	if err := llm.DecodeJSON(out, &qs); err != nil {
		return nil, err
	}
	if len(qs) > 4 {
		qs = qs[:4]
	}
	id, err := d.record(0, "plan", p.Goal, rpc.Turn{Kind: "plan", Question: p.Goal, Answer: strings.Join(qs, "\n")})
	return rpc.PlanQuestionsResult{Questions: qs, Conversation: id}, err
}

func (d *Daemon) planDraft(ctx context.Context, r reply, req rpc.Request) (any, error) {
	p, err := decode[rpc.PlanDraftParams](req.Params)
	if err != nil {
		return nil, err
	}
	client, cfg, err := d.client()
	if err != nil {
		return nil, err
	}
	var qa strings.Builder
	for _, a := range p.Answers {
		fmt.Fprintf(&qa, "Q: %s\nA: %s\n\n", duckctx.Redact(a.Q), duckctx.Redact(a.A))
	}
	user := d.planContext(p.Files) + "\n# Goal\n\n" + duckctx.Redact(p.Goal) + "\n\n# Answers to your questions\n\n" + qa.String()
	out, err := client.Stream(ctx, llm.Review, d.system(cfg, "plan_draft", map[string]string{"mode_name": cfg.Mode}), user, r.delta)
	if err != nil {
		return nil, err
	}
	text := cleanPlan(out)
	asked := "Draft the plan for: " + p.Goal
	if qa.Len() > 0 {
		asked = strings.TrimSpace(qa.String())
	}
	id, err := d.record(p.Conversation, "plan", p.Goal, rpc.Turn{Kind: "plan", Question: asked, Answer: text})
	return rpc.PlanResult{Plan: text, Path: plan.PathFor(d.root, plan.Parse(text).Title), Conversation: id}, err
}

// cleanPlan strips a code fence or preamble the model may have added.
func cleanPlan(out string) string {
	if f := llm.Fenced(out); strings.Contains(f, "## Steps") {
		out = f
	}
	if i := strings.Index(out, "# "); i > 0 {
		out = out[i:]
	}
	return strings.TrimSpace(out) + "\n"
}

func (d *Daemon) planRevise(ctx context.Context, r reply, req rpc.Request) (any, error) {
	p, err := decode[rpc.PlanReviseParams](req.Params)
	if err != nil {
		return nil, err
	}
	client, cfg, err := d.client()
	if err != nil {
		return nil, err
	}
	user := d.planContext(nil) + "\n# Current plan\n\n" + duckctx.Redact(p.Text) + "\n\n# The user says\n\n" + duckctx.Redact(p.Feedback)
	out, err := client.Stream(ctx, llm.Review, d.system(cfg, "plan_revise", nil), user, nil)
	if err != nil {
		return nil, err
	}
	res := rpc.PlanResult{Plan: p.Text, Reply: strings.TrimSpace(out)}
	if f := llm.Fenced(out); strings.Contains(f, "## Steps") {
		res.Plan = strings.TrimSpace(f) + "\n"
		res.Reply = strings.TrimSpace(out[:strings.Index(out, "```")])
	}
	r.delta(res.Reply + "\n")
	answer := res.Reply
	if res.Plan != p.Text {
		answer += "\n\n" + res.Plan
	}
	title := "Revise " + plan.Parse(p.Text).Title
	res.Conversation, err = d.record(p.Conversation, "plan", title, rpc.Turn{Kind: "plan", Question: p.Feedback, Answer: answer})
	return res, err
}

var stepTargetRe = regexp.MustCompile(`(?i)^\s*(?:plan\s+)?step\s+(\d+)\s*$|^\s*next(?:\s+step)?\s*$`)

func (d *Daemon) write(ctx context.Context, req rpc.Request) (any, error) {
	p, err := decode[rpc.WriteParams](req.Params)
	if err != nil {
		return nil, err
	}
	client, cfg, err := d.client()
	if err != nil {
		return nil, err
	}
	snap, inbox, about := d.snapshot(p.About)
	if p.About != 0 && about == nil {
		return nil, fmt.Errorf("no inbox item %d", p.About)
	}
	target := p.Target
	files := append([]string(nil), p.Files...)
	howMuch := modes[cfg.Mode]

	if m := stepTargetRe.FindStringSubmatch(target); m != nil {
		_, text := plan.Active(d.root)
		if text == "" {
			return nil, errors.New("there is no active plan; run duck plan first")
		}
		pl := plan.Parse(text)
		var step plan.Step
		var ok bool
		if m[1] != "" {
			n, _ := strconv.Atoi(m[1])
			step, ok = pl.Step(n)
		} else {
			step, ok = pl.NextStep()
		}
		if !ok {
			return nil, errors.New("no such step in the active plan")
		}
		target = fmt.Sprintf("Plan step %d: %s", step.Num, step.Text)
		for _, f := range plan.Parse(step.Text).Files() {
			files = append(files, f)
		}
		howMuch = ownerRule(step.Owner, cfg.Mode)
	}
	if about != nil {
		target = "Fix the problem in this duck comment: " + itemText(*about) + "\n" + target
		if about.File != "" {
			files = append(files, about.File)
		}
	}
	if p.Selection != nil && p.Selection.File != "" {
		files = append(files, p.Selection.File)
	}
	if len(files) == 0 && snap.Cursor.Path != "" {
		files = append(files, snap.Cursor.Path)
	}

	var s section
	s.add("Files you may edit (current contents)", d.fileContents(files, 80000))
	if len(snap.Rejections) > 0 {
		s.add("Patches the user rejected recently, with their reasons", strings.Join(snap.Rejections, "\n"))
	}
	user := s.String() + "# Context\n\n" + d.brief(snap, inbox, briefOpts{selection: p.Selection}) + "\n# Target\n\n" + duckctx.Redact(target)
	system := d.system(cfg, "write", map[string]string{"howmuch": howMuch})

	var pt rpc.Patch
	for attempt := 0; ; attempt++ {
		out, err := client.Stream(ctx, llm.Review, system, user, nil)
		if err != nil {
			return nil, err
		}
		reason, edits, err := patch.ParseEdits(out)
		if err == nil {
			pt, err = patch.Build(d.root, reason, edits)
		}
		if err == nil {
			for _, f := range pt.Files {
				if duckctx.IsSensitive(f.Path) {
					err = fmt.Errorf("refusing to propose changes to sensitive file %s", f.Path)
				}
			}
		}
		if err == nil {
			break
		}
		if attempt == 1 {
			return nil, fmt.Errorf("the model's patch did not apply cleanly: %w", err)
		}
		user += "\n\n# Your previous reply could not be used\n\n" + err.Error() + "\n\nReply again in the exact output format, copying SEARCH lines verbatim from the files shown."
	}
	asked := p.Target
	if about != nil {
		asked = strings.TrimSpace(fmt.Sprintf("[about #%d %s] %s", about.ID, about.Title, p.Target))
	}
	var paths []string
	for _, f := range pt.Files {
		hunks := "1 hunk"
		if len(f.Hunks) != 1 {
			hunks = fmt.Sprintf("%d hunks", len(f.Hunks))
		}
		paths = append(paths, fmt.Sprintf("%s (%s)", f.Path, hunks))
	}
	conv, err := d.record(0, "write", asked, rpc.Turn{Kind: "write", Question: asked, Answer: pt.Reason + "\nFiles: " + strings.Join(paths, ", ")})
	if err != nil {
		log.Printf("history: %v", err)
	}
	pt.Conversation = conv
	d.query(func() {
		d.nextPatch++
		pt.ID = d.nextPatch
		d.patches[pt.ID] = pt
		// Rejections only reach back a few patches, so don't keep the rest.
		const keepPatches = 50
		for id := range d.patches {
			if id <= d.nextPatch-keepPatches {
				delete(d.patches, id)
			}
		}
	})
	return pt, nil
}

func ownerRule(owner, mode string) string {
	switch owner {
	case "you":
		return "the user owns this step. Write only scaffolding: wiring, imports, signatures and test fixtures, with holes for all the logic."
	case "pair":
		return "this step is paired. Write the boilerplate and the easy parts; leave the core logic as one or two holes."
	case "duck":
		return "the duck owns this step. Write it completely."
	}
	return modes[mode]
}

func (d *Daemon) init(ctx context.Context, r reply) (any, error) {
	client, cfg, err := d.client()
	if err != nil {
		return nil, err
	}
	var s section
	s.add("Repo map", duckctx.RepoMap(d.root))
	var samples []string
	for _, f := range []string{"README.md", "go.mod", "package.json", "pyproject.toml", "Cargo.toml", "Makefile", "justfile", ".editorconfig", "CONTRIBUTING.md", "DUCK.md"} {
		if _, err := os.Stat(filepath.Join(d.root, f)); err == nil {
			samples = append(samples, f)
		}
	}
	s.add("Key files", d.fileContents(samples, 30000))
	s.add("Sample source files", d.sampleSources(4))
	out, err := client.Stream(ctx, llm.Review, d.system(cfg, "init", nil), s.String(), r.delta)
	if err != nil {
		return nil, err
	}
	content := out
	if f := llm.Fenced(out); strings.HasPrefix(strings.TrimSpace(f), "# DUCK.md") {
		content = f
	}
	return rpc.InitResult{Content: strings.TrimSpace(content) + "\n"}, nil
}

// sampleSources shows the start of the most recently changed source files.
func (d *Daemon) sampleSources(n int) string {
	cmd := exec.Command("git", "log", "--name-only", "--format=", "-n", "50")
	cmd.Dir = d.root
	out, _ := cmd.Output()
	var b strings.Builder
	seen := map[string]bool{}
	for _, f := range strings.Split(string(out), "\n") {
		if f == "" || seen[f] || duckctx.IsSensitive(f) || !isSource(f) {
			continue
		}
		seen[f] = true
		data, err := os.ReadFile(filepath.Join(d.root, f))
		if err != nil {
			continue
		}
		lines := strings.Split(string(data), "\n")
		if len(lines) > 80 {
			lines = lines[:80]
		}
		fmt.Fprintf(&b, "### %s (first lines)\n```\n%s\n```\n\n", f, duckctx.Redact(strings.Join(lines, "\n")))
		if len(seen) == n {
			break
		}
	}
	return b.String()
}

func isSource(f string) bool {
	switch filepath.Ext(f) {
	case ".go", ".ts", ".tsx", ".js", ".py", ".rb", ".rs", ".java", ".kt", ".lua", ".c", ".cpp", ".cs", ".php", ".swift", ".ex":
		return true
	}
	return false
}

func (d *Daemon) holes() []rpc.Hole {
	cmd := exec.Command("git", "grep", "-n", "-I", "--untracked", "-F", trigger.HoleMarker)
	cmd.Dir = d.root
	out, _ := cmd.Output()
	holes := []rpc.Hole{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) < 3 {
			continue
		}
		n, _ := strconv.Atoi(parts[1])
		text := parts[2]
		if i := strings.Index(text, trigger.HoleMarker); i >= 0 {
			text = text[i:]
		}
		holes = append(holes, rpc.Hole{File: parts[0], Line: n, Text: strings.TrimSpace(text)})
	}
	return holes
}
