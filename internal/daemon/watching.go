package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	duckctx "github.com/atasoya/duckcode/internal/context"
	"github.com/atasoya/duckcode/internal/llm"
	"github.com/atasoya/duckcode/internal/plan"
	"github.com/atasoya/duckcode/internal/rpc"
	"github.com/atasoya/duckcode/internal/trigger"
)

// quietAfter is how long output must pause before pending errors are triaged.
const quietAfter = 2 * time.Second

// notify handles editor and watch events. It never replies.
func (d *Daemon) notify(req rpc.Request) {
	switch req.Method {
	case "event.save":
		if p, err := decode[rpc.SaveEvent](req.Params); err == nil {
			d.do(func() { d.onSave(d.store.Rel(p.Path)) })
		}
	case "event.cursor":
		if p, err := decode[rpc.CursorEvent](req.Params); err == nil {
			d.do(func() {
				p.Path = d.store.Rel(p.Path)
				d.store.Cursor = p
			})
		}
	case "event.diagnostics":
		if p, err := decode[rpc.DiagnosticsEvent](req.Params); err == nil {
			d.do(func() {
				rel := d.store.Rel(p.Path)
				if rel == "" {
					return
				}
				if len(p.Items) == 0 {
					delete(d.store.Diagnostics, rel)
				} else {
					d.store.Diagnostics[rel] = p.Items
				}
			})
		}
	case "event.open":
		if p, err := decode[rpc.OpenEvent](req.Params); err == nil {
			d.do(func() {
				var open []string
				for _, path := range p.Paths {
					if rel := d.store.Rel(path); rel != "" {
						open = append(open, rel)
					}
				}
				d.store.Open = open
			})
		}
	case "event.start":
		if p, err := decode[rpc.CommandEvent](req.Params); err == nil {
			d.do(func() {
				d.store.StartCommand(p.Cmd)
				d.errs.Reset()
			})
		}
	case "event.output":
		if p, err := decode[rpc.CommandEvent](req.Params); err == nil {
			d.do(func() { d.onOutput(p.Data) })
		}
	case "event.exit":
		if p, err := decode[rpc.CommandEvent](req.Params); err == nil {
			d.do(func() { d.onExit(p.Cmd, p.Code) })
		}
	}
}

func (d *Daemon) onSave(rel string) {
	before, _ := d.store.Known(rel)
	after, diff, ok := d.store.RecordSave(rel)
	if !ok {
		return
	}
	var planFiles []string
	if _, text := plan.Active(d.root); text != "" {
		planFiles = plan.Parse(text).Files()
	}
	for _, c := range trigger.OnSave(rel, before, after, diff, planFiles, duckctx.FindSecret) {
		c.Evidence = duckctx.Redact(c.Evidence)
		d.consider(c)
	}
}

func (d *Daemon) onOutput(data string) {
	lines := d.store.AddOutput(data)
	if c := d.errs.Lines(lines, time.Now()); c != nil {
		d.consider(*c)
	}
	if d.quietTimer != nil {
		d.quietTimer.Stop()
	}
	d.quietTimer = time.AfterFunc(quietAfter, func() {
		d.do(func() {
			if !d.store.Command.Running {
				return
			}
			if c := d.errs.Flush(d.store.OutputTail(80)); c != nil {
				d.store.AddError(c.Evidence)
				d.consider(*c)
			}
		})
	})
}

func (d *Daemon) onExit(cmd string, code int) {
	if d.quietTimer != nil {
		d.quietTimer.Stop()
	}
	d.errs.Reset() // the exit supersedes any pending burst
	d.store.EndCommand(code)
	if code != 0 {
		d.store.AddError(fmt.Sprintf("$ %s (exit %d)\n%s", cmd, code, capTail(d.store.Command.Tail, 3000)))
	}
	c := trigger.OnExit(cmd, code, d.store.Command.Tail, d.failedBefore[cmd])
	d.failedBefore[cmd] = code != 0
	if c == nil {
		return
	}
	if c.Kind == trigger.Progress {
		c.Evidence = "Tests pass now: " + cmd
	}
	if !d.consider(*c) && c.Kind == trigger.CommandFailed {
		// duck watch waits for this; tell it nothing is coming.
		d.emitTriaged(triagedEvent{Key: c.Key})
	}
}

func (d *Daemon) onGit() {
	head := duckctx.HeadCommit(d.root)
	if head == "" || head == d.head {
		return
	}
	d.head = head
	d.consider(trigger.Candidate{Kind: trigger.Progress, Key: "commit:" + head, RuleOnly: true, Evidence: "You committed " + head[:min(8, len(head))]})
}

var volumeRank = map[string]int{"quiet": 3, "normal": 2, "chatty": 1}

// consider runs a candidate through the gate, and then either posts it
// directly (rule-only) or starts triage. It reports whether triage started.
func (d *Daemon) consider(c trigger.Candidate) bool {
	if !d.gate.Allow(c, time.Now()) {
		return false
	}
	switch {
	case c.Kind == trigger.Progress:
		d.progress(c)
	case c.RuleOnly:
		d.addItem(rpc.Item{
			Kind: kindFor(c.Kind), Severity: c.Severity, Title: c.Title, Body: c.Body,
			File: c.File, Line: c.Line, Key: c.Key, Interrupt: c.Kind == trigger.Secret,
		})
	default:
		d.startTriage(c)
		return true
	}
	return false
}

func kindFor(k trigger.Kind) string {
	switch k {
	case trigger.Drift:
		return "question"
	case trigger.HoleFilled:
		return "hole"
	case trigger.Progress:
		return "progress"
	}
	return "comment"
}

// progress suggests ticking the next plan step. The duck never ticks it.
func (d *Daemon) progress(c trigger.Candidate) {
	_, text := plan.Active(d.root)
	step, ok := plan.Parse(text).NextStep()
	if !ok {
		return
	}
	d.addItem(rpc.Item{
		Kind: "progress", Severity: rpc.ShouldFix, Key: c.Key, Step: step.Num,
		Title: fmt.Sprintf("Step %d looks done — tick it?", step.Num),
		Body:  fmt.Sprintf("%s. If step %d (%s) is finished, tick it with `duck plan tick %d` or :Duck tick %d.", c.Evidence, step.Num, step.Text, step.Num, step.Num),
	})
}

type triageResult struct {
	Speak    bool         `json:"speak"`
	Severity rpc.Severity `json:"severity"`
	Reason   string       `json:"reason"`
}

type commentResult struct {
	Title    string       `json:"title"`
	Body     string       `json:"body"`
	Severity rpc.Severity `json:"severity"`
	File     string       `json:"file"`
	Line     int          `json:"line"`
	Step     int          `json:"step"`
}

var momentText = map[trigger.Kind]string{
	trigger.CommandFailed:  "The watched command failed.",
	trigger.RepeatedError:  "The same error appeared three times in the watched command's output.",
	trigger.ErrorsInOutput: "Errors appeared in the watched command's output and it went quiet.",
	trigger.Edit:           "The user saved a change.",
	trigger.HoleFilled:     "The user filled a hole the duck left.",
}

// startTriage runs triage and, if it says to speak, the comment call, off the
// pipeline. A newer candidate with the same key cancels a stale one.
func (d *Daemon) startTriage(c trigger.Candidate) {
	if old, ok := d.inflight[c.Key]; ok {
		old.cancel()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	call := &inflight{cancel}
	d.inflight[c.Key] = call
	snap := d.store.Snap()
	inbox := append([]rpc.Item(nil), d.inbox...)
	threshold := volumeRank[d.volume]

	go func() {
		defer d.do(func() {
			if d.inflight[c.Key] == call {
				delete(d.inflight, c.Key)
			}
		})
		defer cancel()
		it, err := d.triage(ctx, c, snap, inbox, threshold)
		if err != nil && ctx.Err() == nil {
			log.Printf("triage %s: %v", c.Key, err)
		}
		d.do(func() {
			if it != nil {
				d.addItem(*it)
			}
			ev := triagedEvent{Key: c.Key, Spoke: it != nil}
			if err != nil {
				ev.Error = err.Error()
			}
			d.emitTriaged(ev)
		})
	}()
}

func (d *Daemon) triage(ctx context.Context, c trigger.Candidate, snap duckctx.Snapshot, inbox []rpc.Item, threshold int) (*rpc.Item, error) {
	client, cfg, err := d.client()
	if err != nil {
		return nil, err
	}
	var moment section
	moment.add("Moment", momentText[c.Kind])
	if c.File != "" {
		moment.add("File", c.File)
	}
	moment.add("Evidence", capTail(c.Evidence, 12000))
	if len(snap.Dismissals) > 0 {
		moment.add("Comments the user dismissed recently (don't repeat these)", strings.Join(snap.Dismissals, "\n"))
	}
	user := moment.String() + "\n# Context\n\n" + d.brief(snap, inbox, briefOpts{})

	commentPrompt := "comment"
	if c.Kind == trigger.HoleFilled {
		// The user asked for this scaffold, so the review of their piece
		// always comes back; no triage.
		commentPrompt = "hole_review"
		files := []string{c.File}
		user = moment.String() + "\n" + d.fileContents(files, 30000) + "\n# Context\n\n" + d.brief(snap, inbox, briefOpts{})
	} else {
		out, err := client.Stream(ctx, llm.Triage, d.system(cfg, "triage", nil), user, nil)
		if err != nil {
			return nil, err
		}
		var t triageResult
		if err := llm.DecodeJSON(out, &t); err != nil {
			return nil, fmt.Errorf("triage reply: %w", err)
		}
		if !t.Speak || t.Severity.Rank() < threshold {
			return nil, nil
		}
		user += "\n## Triage note\n\n" + string(t.Severity) + ": " + t.Reason + "\n"
	}

	out, err := client.Stream(ctx, llm.Review, d.system(cfg, commentPrompt, nil), user, nil)
	if err != nil {
		return nil, err
	}
	var r commentResult
	if err := llm.DecodeJSON(out, &r); err != nil || r.Title == "" {
		return nil, fmt.Errorf("comment reply: %v", err)
	}
	if r.Severity.Rank() == 0 {
		r.Severity = rpc.ShouldFix
	}
	if c.Kind != trigger.HoleFilled && r.Severity.Rank() < threshold {
		return nil, nil
	}
	if r.File == "" {
		r.File = c.File
	}
	return &rpc.Item{
		Kind: kindFor(c.Kind), Severity: r.Severity, Title: r.Title, Body: r.Body,
		File: r.File, Line: r.Line, Step: r.Step, Key: c.Key,
	}, nil
}

const keepInbox = 50

func (d *Daemon) inboxPath() string { return filepath.Join(d.root, ".duck", "state", "inbox.json") }

func (d *Daemon) loadInbox() {
	data, err := os.ReadFile(d.inboxPath())
	if err != nil {
		return
	}
	json.Unmarshal(data, &d.inbox)
	for _, it := range d.inbox {
		d.nextItem = max(d.nextItem, it.ID)
	}
}

func (d *Daemon) saveInbox() {
	data, _ := json.MarshalIndent(d.inbox, "", "  ")
	os.WriteFile(d.inboxPath(), data, 0o644)
}

func (d *Daemon) addItem(it rpc.Item) {
	d.nextItem++
	it.ID = d.nextItem
	it.Created = time.Now()
	d.inbox = append(d.inbox, it)
	if len(d.inbox) > keepInbox {
		d.inbox = d.inbox[len(d.inbox)-keepInbox:]
	}
	d.saveInbox()
	d.broadcast(&it)
}

// visible is the inbox filtered by the watching threshold. Questions about
// the user's own actions (holes, progress) show at every volume but quiet.
func (d *Daemon) visible() []rpc.Item {
	threshold := volumeRank[d.volume]
	out := []rpc.Item{}
	for _, it := range d.inbox {
		if it.Severity.Rank() >= threshold || (it.Kind == "hole" && d.volume != "quiet") {
			out = append(out, it)
		}
	}
	return out
}

// triagedEvent tells watchers that the duck finished looking at a moment.
type triagedEvent struct {
	Key   string `json:"key"`
	Spoke bool   `json:"spoke"`
	Error string `json:"error,omitempty"`
}

func (d *Daemon) emitTriaged(ev triagedEvent) {
	for c, id := range d.subs {
		reply{c, id}.event("triaged", ev)
	}
}

type inboxEvent struct {
	rpc.InboxResult
	New *rpc.Item `json:"new,omitempty"`
}

func (d *Daemon) broadcast(newItem *rpc.Item) {
	ev := inboxEvent{InboxResult: rpc.InboxResult{Items: d.visible(), Volume: d.volume}}
	if newItem != nil && (newItem.Severity.Rank() >= volumeRank[d.volume] || (newItem.Kind == "hole" && d.volume != "quiet")) {
		ev.New = newItem
	}
	for c, id := range d.subs {
		reply{c, id}.event("inbox", ev)
	}
}

func (d *Daemon) dismiss(id int, reason string) error {
	for i, it := range d.inbox {
		if it.ID != id {
			continue
		}
		d.inbox = append(d.inbox[:i], d.inbox[i+1:]...)
		d.gate.Dismiss(it.Key)
		if it.Kind == "comment" {
			note := it.Title
			if reason != "" {
				note += " — user said: " + reason
			}
			d.store.AddDismissal(note)
		}
		d.saveInbox()
		d.broadcast(nil)
		return nil
	}
	return fmt.Errorf("no inbox item %d", id)
}
