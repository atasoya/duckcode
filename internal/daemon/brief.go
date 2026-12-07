package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	duckctx "github.com/atasoya/duckcode/internal/context"
	"github.com/atasoya/duckcode/internal/llm"
	"github.com/atasoya/duckcode/internal/plan"
	"github.com/atasoya/duckcode/internal/rpc"
	"github.com/atasoya/duckcode/prompts"
)

var voices = map[string]string{
	"mentor": "mentor. The user is learning. Explain the why, prefer guiding questions and hints over answers, and point out what is worth understanding.",
	"peer":   "peer. The user is an experienced developer. Be direct, skip basics, talk tradeoffs.",
}

var modes = map[string]string{
	"learn":    "learn. Leave the core logic for the user to write; propose scaffolds with holes.",
	"balanced": "balanced. Write boilerplate and wiring; leave core business logic and design decisions to the user unless they ask.",
	"ship":     "ship. Write complete code when asked, still for the user's approval.",
}

func (d *Daemon) system(cfg *llm.Config, task string, vars map[string]string) string {
	duckmd := "(none yet; follow the conventions visible in the code)"
	if data, err := os.ReadFile(filepath.Join(d.root, "DUCK.md")); err == nil {
		duckmd = capHead(duckctx.Redact(string(data)), 8000)
	}
	all := map[string]string{"voice": voices[cfg.Voice], "mode": modes[cfg.Mode], "duckmd": duckmd}
	for k, v := range vars {
		all[k] = v
	}
	return prompts.Get("system", all) + "\n\n# Task\n\n" + prompts.Get(task, all)
}

// section collects named blocks of context for a prompt.
type section struct{ b strings.Builder }

func (s *section) add(title, body string) {
	body = strings.TrimSpace(body)
	if body == "" {
		return
	}
	fmt.Fprintf(&s.b, "## %s\n\n%s\n\n", title, body)
}

func (s *section) String() string { return s.b.String() }

func capHead(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "\n[… truncated]"
}

func capTail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "[… earlier output truncated]\n" + s[len(s)-n:]
}

type briefOpts struct {
	diff      bool // include the full uncommitted diff
	selection *rpc.Selection
	files     []string
	about     *rpc.Item
	thread    []rpc.Turn // the conversation this request continues
}

// brief renders what the duck knows right now as prompt context.
func (d *Daemon) brief(snap duckctx.Snapshot, inbox []rpc.Item, o briefOpts) string {
	var s section
	if path, text := plan.Active(d.root); path != "" {
		rel, _ := filepath.Rel(d.root, path)
		s.add("Active plan ("+rel+")", text)
	}
	if o.about != nil {
		s.add("The duck comment the user is asking about", itemText(*o.about))
	}
	if o.selection != nil && o.selection.Text != "" {
		s.add(fmt.Sprintf("Selection (%s:%d-%d)", o.selection.File, o.selection.Start, o.selection.End),
			duckctx.Redact(o.selection.Text))
	}
	s.add("Files the user pointed at", d.fileContents(o.files, 40000))
	if c := snap.Cursor; c.Path != "" {
		body := fmt.Sprintf("%s line %d", c.Path, c.Line)
		if c.Function != "" {
			body += "\nEnclosing function:\n" + capHead(duckctx.Redact(c.Function), 6000)
		}
		s.add("Cursor", body)
	}
	if cmd := snap.Command; cmd.Cmd != "" {
		state := "running"
		if !cmd.Running {
			state = fmt.Sprintf("exited with code %d", cmd.Code)
		}
		s.add(fmt.Sprintf("Watched command: %s (%s)", cmd.Cmd, state), capTail(cmd.Tail, 8000))
	}
	s.add("Recent errors", capTail(strings.Join(snap.Errors, "\n---\n"), 6000))
	s.add("Editor diagnostics", diagnostics(snap.Diagnostics))
	if o.diff {
		s.add("Uncommitted diff", capHead(duckctx.WorkingDiff(d.root), 60000))
	} else {
		var saves []string
		for i := len(snap.Saves) - 1; i >= 0 && len(saves) < 4; i-- {
			saves = append(saves, snap.Saves[i].Diff)
		}
		s.add("Recent saves (newest first)", capHead(strings.Join(saves, "\n"), 20000))
		if len(snap.Saves) == 0 {
			s.add("Uncommitted diff", capHead(duckctx.WorkingDiff(d.root), 20000))
		}
	}
	if len(snap.Open) > 0 {
		s.add("Files open in the editor", strings.Join(snap.Open, "\n"))
	}
	var recent []string
	for i := len(inbox) - 1; i >= 0 && len(recent) < 3; i-- {
		recent = append(recent, itemText(inbox[i]))
	}
	s.add("Recent duck comments", strings.Join(recent, "\n\n"))
	s.add("This conversation so far", thread(o.thread))
	return s.String()
}

func itemText(it rpc.Item) string {
	loc := ""
	if it.File != "" {
		loc = fmt.Sprintf(" (%s:%d)", it.File, it.Line)
	}
	return fmt.Sprintf("[%s] %s%s\n%s", it.Severity, it.Title, loc, it.Body)
}

func diagnostics(m map[string][]rpc.Diagnostic) string {
	paths := make([]string, 0, len(m))
	for p := range m {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var b strings.Builder
	n := 0
	for _, p := range paths {
		for _, it := range m[p] {
			if it.Severity != "error" && it.Severity != "warning" {
				continue
			}
			if n++; n > 40 {
				return b.String() + "[… more]\n"
			}
			fmt.Fprintf(&b, "%s:%d %s: %s\n", p, it.Line, it.Severity, it.Message)
		}
	}
	return b.String()
}

// fileContents reads repo files for a prompt, skipping sensitive and ignored ones.
func (d *Daemon) fileContents(files []string, budget int) string {
	var b strings.Builder
	seen := map[string]bool{}
	for _, f := range files {
		rel := duckctx.Rel(d.root, f)
		if rel == "" || seen[rel] {
			continue
		}
		seen[rel] = true
		if duckctx.IsSensitive(rel) {
			fmt.Fprintf(&b, "%s: (not sent: sensitive file)\n\n", rel)
			continue
		}
		if duckctx.IsIgnored(d.root, rel) {
			fmt.Fprintf(&b, "%s: (not sent: gitignored)\n\n", rel)
			continue
		}
		data, err := os.ReadFile(filepath.Join(d.root, rel))
		if err != nil {
			fmt.Fprintf(&b, "%s: (does not exist yet)\n\n", rel)
			continue
		}
		if b.Len()+len(data) > budget {
			fmt.Fprintf(&b, "%s: (not sent: over the size budget)\n\n", rel)
			continue
		}
		fmt.Fprintf(&b, "### %s\n```\n%s\n```\n\n", rel, duckctx.Redact(strings.TrimRight(string(data), "\n")))
	}
	return b.String()
}

// thread renders the last turns of a conversation, oldest first.
func thread(turns []rpc.Turn) string {
	const keep = 10
	if len(turns) > keep {
		turns = turns[len(turns)-keep:]
	}
	var out []string
	for _, t := range turns {
		out = append(out, "User: "+duckctx.Redact(t.Question)+"\nDuck: "+capHead(duckctx.Redact(t.Answer), 3000))
	}
	return capTail(strings.Join(out, "\n\n"), 30000)
}
