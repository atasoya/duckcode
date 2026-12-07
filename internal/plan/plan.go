// Package plan parses and edits plan files in .duck/plans/. Functions here
// return new file contents; clients decide when to write them.
package plan

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type Step struct {
	Num   int
	Done  bool
	Text  string
	Owner string // you, pair or duck
	Line  int    // 0-based line in the plan text
}

type Plan struct {
	Title  string
	Status string
	Steps  []Step
	Text   string
	Path   string // set by List
}

var (
	stepRe   = regexp.MustCompile(`^\s*[-*]\s+\[([ xX])\]\s+(\d+)\.\s+(.*?)\s*$`)
	ownerRe  = regexp.MustCompile(`\s+[—–-]+\s+(you|pair|duck)$`)
	statusRe = regexp.MustCompile(`^status:\s*(\S+)`)
	codeRe   = regexp.MustCompile("`([^`\\s]+\\.[A-Za-z0-9]+)`")
)

var Owners = []string{"you", "pair", "duck"}

func Parse(text string) Plan {
	p := Plan{Text: text}
	for i, line := range strings.Split(text, "\n") {
		if p.Title == "" && strings.HasPrefix(line, "# ") {
			p.Title = strings.TrimSpace(line[2:])
			continue
		}
		if m := statusRe.FindStringSubmatch(line); m != nil && p.Status == "" {
			p.Status = m[1]
			continue
		}
		m := stepRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		s := Step{Done: m[1] != " ", Text: m[3], Line: i}
		fmt.Sscan(m[2], &s.Num)
		if o := ownerRe.FindStringSubmatch(s.Text); o != nil {
			s.Owner = o[1]
			s.Text = strings.TrimSpace(s.Text[:len(s.Text)-len(o[0])])
		}
		p.Steps = append(p.Steps, s)
	}
	return p
}

func (p Plan) Step(n int) (Step, bool) {
	for _, s := range p.Steps {
		if s.Num == n {
			return s, true
		}
	}
	return Step{}, false
}

// NextStep is the first step not yet ticked.
func (p Plan) NextStep() (Step, bool) {
	for _, s := range p.Steps {
		if !s.Done {
			return s, true
		}
	}
	return Step{}, false
}

// Files lists the file paths the plan mentions in backticks.
func (p Plan) Files() []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range codeRe.FindAllStringSubmatch(p.Text, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}

func (p Plan) editStep(n int, edit func(s Step) string) (string, error) {
	s, ok := p.Step(n)
	if !ok {
		return "", fmt.Errorf("the plan has no step %d", n)
	}
	lines := strings.Split(p.Text, "\n")
	lines[s.Line] = edit(s)
	return strings.Join(lines, "\n"), nil
}

func formatStep(s Step) string {
	box := " "
	if s.Done {
		box = "x"
	}
	line := fmt.Sprintf("- [%s] %d. %s", box, s.Num, s.Text)
	if s.Owner != "" {
		line += " — " + s.Owner
	}
	return line
}

// Tick marks step n done and returns the new plan text.
func Tick(text string, n int) (string, error) { return SetDone(text, n, true) }

// SetDone ticks or unticks step n.
func SetDone(text string, n int, done bool) (string, error) {
	return Parse(text).editStep(n, func(s Step) string { s.Done = done; return formatStep(s) })
}

// SetOwner changes who writes step n.
func SetOwner(text string, n int, owner string) (string, error) {
	valid := false
	for _, o := range Owners {
		valid = valid || o == owner
	}
	if !valid {
		return "", fmt.Errorf("owner must be one of %s", strings.Join(Owners, ", "))
	}
	return Parse(text).editStep(n, func(s Step) string { s.Owner = owner; return formatStep(s) })
}

func Dir(root string) string { return filepath.Join(root, ".duck", "plans") }

// Active returns the path and text of the active plan, or "" when there is none.
// With several active plans, the most recently edited one wins.
func Active(root string) (string, string) {
	entries, _ := filepath.Glob(filepath.Join(Dir(root), "*.md"))
	var best, bestText string
	var bestMod int64
	for _, path := range entries {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if Parse(string(data)).Status != "active" {
			continue
		}
		info, err := os.Stat(path)
		if err == nil && info.ModTime().UnixNano() > bestMod {
			best, bestText, bestMod = path, string(data), info.ModTime().UnixNano()
		}
	}
	return best, bestText
}

// List returns every plan file with its title and status.
func List(root string) []Plan {
	entries, _ := filepath.Glob(filepath.Join(Dir(root), "*.md"))
	var out []Plan
	for _, path := range entries {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		p := Parse(string(data))
		p.Path = path
		out = append(out, p)
	}
	return out
}

// PathFor picks a file name for a new plan from its title.
func PathFor(root, title string) string {
	slug := strings.Trim(regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(strings.ToLower(title), "-"), "-")
	if len(slug) > 50 {
		slug = strings.TrimRight(slug[:50], "-")
	}
	if slug == "" {
		slug = "plan"
	}
	path := filepath.Join(Dir(root), slug+".md")
	for i := 2; ; i++ {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return path
		}
		path = filepath.Join(Dir(root), fmt.Sprintf("%s-%d.md", slug, i))
	}
}

// Deactivate returns text with its status set to done, so a new plan can
// become the one active plan.
func Deactivate(text string) string { return SetStatus(text, "done") }

// SetStatus returns text with its status line set, adding one under the title
// when there is none.
func SetStatus(text, status string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if statusRe.MatchString(l) {
			lines[i] = "status: " + status
			return strings.Join(lines, "\n")
		}
	}
	for i, l := range lines {
		if strings.HasPrefix(l, "# ") {
			lines = append(lines[:i+1], append([]string{"", "status: " + status}, lines[i+1:]...)...)
			return strings.Join(lines, "\n")
		}
	}
	return "status: " + status + "\n" + text
}

// Save writes the plan at path and makes it the one active plan: every other
// active plan is marked done first. Callers confirm with the user before
// replacing an active plan.
func Save(root, path, text string) error {
	for _, p := range List(root) {
		if p.Path != path && p.Status == "active" {
			if err := os.WriteFile(p.Path, []byte(Deactivate(p.Text)), 0o644); err != nil {
				return err
			}
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(SetStatus(text, "active")), 0o644)
}
