// Package trigger holds the cheap rules that turn raw events into candidate
// moments to speak. Rules decide only whether a moment is worth a look; the
// triage model decides whether to actually say something.
package trigger

import (
	"regexp"
	"strings"
	"time"

	"github.com/atasoya/duckcode/internal/rpc"
)

type Kind string

const (
	CommandFailed  Kind = "command_failed"
	RepeatedError  Kind = "repeated_error"
	ErrorsInOutput Kind = "errors_in_output"
	Edit           Kind = "edit"
	HoleFilled     Kind = "hole_filled"
	Secret         Kind = "secret"
	Drift          Kind = "drift"
	Progress       Kind = "progress"
)

type Candidate struct {
	Kind     Kind
	Key      string // identifies "the same thing" for cooldowns and dismissals
	Evidence string
	File     string
	Line     int
	// Rule-only candidates skip the models and become inbox items as is.
	RuleOnly bool
	Severity rpc.Severity
	Title    string
	Body     string
}

// HoleMarker marks code the duck left for the user to write.
const HoleMarker = "🦆 YOUR TURN"

func FindHoles(rel, content string) []rpc.Hole {
	var out []rpc.Hole
	for i, line := range strings.Split(content, "\n") {
		if j := strings.Index(line, HoleMarker); j >= 0 {
			out = append(out, rpc.Hole{File: rel, Line: i + 1, Text: strings.TrimSpace(line[j:])})
		}
	}
	return out
}

var testCmdRe = regexp.MustCompile(`(?i)\b(test|tests|spec|jest|vitest|pytest|rspec|mocha|ava|check|ctest)\b`)

func IsTestCommand(cmd string) bool { return testCmdRe.MatchString(cmd) }

var (
	errorLineRe = regexp.MustCompile(`(?i)(\berror\b|\berrors\b|^\s*--- FAIL|^FAIL\b|\bfailed\b|\bfailure\b|panic:|exception|traceback|undefined:|cannot find|segmentation fault|✗|✘|×)`)
	notErrorRe  = regexp.MustCompile(`(?i)\b0 (failed|errors?|failures?)\b|\b(failed|errors?|failures?):? 0\b|no errors`)
	numRe       = regexp.MustCompile(`0x[0-9a-fA-F]+|\d+`)
	spaceRe     = regexp.MustCompile(`\s+`)
)

func IsErrorLine(line string) bool {
	return errorLineRe.MatchString(line) && !notErrorRe.MatchString(line)
}

// Normalize makes two occurrences of the same error compare equal: numbers,
// addresses and whitespace runs are folded.
func Normalize(line string) string {
	line = numRe.ReplaceAllString(line, "N")
	line = spaceRe.ReplaceAllString(strings.TrimSpace(line), " ")
	if len(line) > 160 {
		line = line[:160]
	}
	return line
}

// OnExit handles the end of a watched command.
func OnExit(cmd string, code int, tail string, failedBefore bool) *Candidate {
	if code != 0 {
		first := ""
		for _, l := range strings.Split(tail, "\n") {
			if IsErrorLine(l) {
				first = Normalize(l)
				break
			}
		}
		return &Candidate{Kind: CommandFailed, Key: "exit:" + cmd + ":" + first, Evidence: tail}
	}
	if failedBefore && IsTestCommand(cmd) {
		return &Candidate{Kind: Progress, Key: "pass:" + cmd, RuleOnly: true}
	}
	return nil
}

// Errors watches command output for errors that repeat or pile up.
type Errors struct {
	window  time.Duration
	seen    map[string][]time.Time
	pending []string
}

func NewErrors() *Errors {
	return &Errors{window: 10 * time.Minute, seen: map[string][]time.Time{}}
}

// Lines feeds complete output lines. It returns a candidate the moment the
// same error is seen for the third time within the window.
func (e *Errors) Lines(lines []string, now time.Time) *Candidate {
	var found *Candidate
	for _, l := range lines {
		if !IsErrorLine(l) {
			continue
		}
		e.pending = append(e.pending, l)
		key := Normalize(l)
		times := e.seen[key][:0]
		for _, t := range e.seen[key] {
			if now.Sub(t) < e.window {
				times = append(times, t)
			}
		}
		times = append(times, now)
		e.seen[key] = times
		if len(times) == 3 && found == nil {
			found = &Candidate{Kind: RepeatedError, Key: "repeat:" + key, Evidence: l}
		}
	}
	return found
}

// Flush is called when output goes quiet. It returns the errors seen since the
// last flush as one candidate, for watch-mode runners that never exit.
func (e *Errors) Flush(tail string) *Candidate {
	if len(e.pending) == 0 {
		return nil
	}
	key := "burst:" + Normalize(e.pending[0])
	e.pending = nil
	return &Candidate{Kind: ErrorsInOutput, Key: key, Evidence: tail}
}

// Reset forgets pending errors, for a new command.
func (e *Errors) Reset() { e.pending = nil }

// OnSave runs the save rules. before is the previous content ("" if unknown),
// planFiles are paths the active plan mentions. Repeat drift questions are
// held back by the Gate: once per day, and never again once dismissed.
func OnSave(rel, before, after, diff string, planFiles []string, findSecret func(string) string) []Candidate {
	var out []Candidate
	added := addedLines(diff)
	if s := findSecret(added); s != "" {
		out = append(out, Candidate{
			Kind: Secret, Key: "secret:" + rel, File: rel, Line: lineOf(after, s),
			RuleOnly: true, Severity: rpc.Blocker,
			Title: "Possible secret in " + rel,
			Body:  "This save adds something that looks like a credential. Move it to an environment variable or a gitignored file before it gets committed. duck redacts it from anything it sends to a model.",
		})
	}
	if n := strings.Count(before, HoleMarker); n > 0 && strings.Count(after, HoleMarker) < n {
		out = append(out, Candidate{Kind: HoleFilled, Key: "hole:" + rel, File: rel, Evidence: diff})
	}
	if len(planFiles) > 0 && !mentions(planFiles, rel) {
		out = append(out, Candidate{
			Kind: Drift, Key: "drift:" + rel, File: rel, RuleOnly: true, Severity: rpc.ShouldFix,
			Title: rel + " is outside the plan — intentional?",
			Body:  "The active plan doesn't mention this file. Dismiss this if the change is intentional and the duck won't ask about this file again.",
		})
	}
	if changed := strings.Count(added, "\n"); changed >= 4 {
		out = append(out, Candidate{Kind: Edit, Key: "edit:" + rel, File: rel, Evidence: diff})
	}
	return out
}

func mentions(planFiles []string, rel string) bool {
	for _, f := range planFiles {
		if f == rel || strings.HasSuffix(rel, "/"+f) || strings.HasPrefix(rel, strings.TrimSuffix(f, "/")+"/") {
			return true
		}
	}
	return false
}

func addedLines(diff string) string {
	var b strings.Builder
	for _, l := range strings.Split(diff, "\n") {
		if strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++") {
			b.WriteString(l[1:] + "\n")
		}
	}
	return b.String()
}

func lineOf(content, needle string) int {
	if i := strings.Index(content, needle); i >= 0 {
		return strings.Count(content[:i], "\n") + 1
	}
	return 0
}

// Gate enforces cooldowns and remembers dismissed keys.
type Gate struct {
	last      map[string]time.Time
	dismissed map[string]bool
}

func NewGate() *Gate { return &Gate{last: map[string]time.Time{}, dismissed: map[string]bool{}} }

var cooldowns = map[Kind]time.Duration{
	CommandFailed:  5 * time.Minute,
	RepeatedError:  15 * time.Minute,
	ErrorsInOutput: 5 * time.Minute,
	Edit:           3 * time.Minute,
	HoleFilled:     0,
	Secret:         30 * time.Minute,
	Drift:          24 * time.Hour,
	Progress:       10 * time.Minute,
}

// Allow reports whether c may go on to triage now, and records it if so.
func (g *Gate) Allow(c Candidate, now time.Time) bool {
	if g.dismissed[c.Key] {
		return false
	}
	if t, ok := g.last[c.Key]; ok && now.Sub(t) < cooldowns[c.Kind] {
		return false
	}
	g.last[c.Key] = now
	return true
}

func (g *Gate) Dismiss(key string) {
	if key != "" {
		g.dismissed[key] = true
	}
}
