// Package context is the daemon's rolling memory of the session: saves and
// their diffs, errors, the cursor, editor diagnostics and recent questions.
//
// A Store is owned by the daemon's pipeline goroutine and is not safe for
// concurrent use; other goroutines work from a Snapshot.
package context

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/atasoya/duckcode/internal/rpc"
)

type Save struct {
	Path string
	Diff string
	Time time.Time
}

type Command struct {
	Cmd     string
	Running bool
	Code    int
	Tail    string // last lines of output, ANSI stripped
	Ended   time.Time
}

type Exchange struct {
	Question string
	Answer   string
}

type Snapshot struct {
	Root        string
	Saves       []Save
	Errors      []string
	Diagnostics map[string][]rpc.Diagnostic
	Cursor      rpc.CursorEvent
	Open        []string
	Command     Command
	History     []Exchange
	Rejections  []string
	Dismissals  []string
}

type Store struct {
	Snapshot
	files  map[string]string // last known content per file
	output []string          // lines of the running command
}

const (
	keepSaves   = 8
	keepErrors  = 10
	keepHistory = 3
	keepOutput  = 200
)

func NewStore(root string) *Store {
	return &Store{
		Snapshot: Snapshot{Root: root, Diagnostics: map[string][]rpc.Diagnostic{}},
		files:    map[string]string{},
	}
}

// Snap copies the store for use outside the pipeline goroutine.
func (s *Store) Snap() Snapshot {
	c := s.Snapshot
	c.Saves = append([]Save(nil), s.Saves...)
	c.Errors = append([]string(nil), s.Errors...)
	c.Open = append([]string(nil), s.Open...)
	c.History = append([]Exchange(nil), s.History...)
	c.Rejections = append([]string(nil), s.Rejections...)
	c.Dismissals = append([]string(nil), s.Dismissals...)
	c.Diagnostics = make(map[string][]rpc.Diagnostic, len(s.Diagnostics))
	for k, v := range s.Diagnostics {
		c.Diagnostics[k] = v
	}
	if s.Command.Running {
		c.Command.Tail = strings.Join(s.output, "\n")
	}
	return c
}

func (s *Store) Rel(path string) string { return Rel(s.Root, path) }

// Rel makes path relative to root. It returns "" for paths outside it.
func Rel(root, path string) string {
	if path == "" {
		return ""
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || strings.HasPrefix(rel, "..") {
		return ""
	}
	return filepath.ToSlash(rel)
}

// RecordSave reads the saved file and returns its content and the diff since
// the last save the store saw (or since HEAD the first time). ok is false
// when nothing changed or the file should be ignored. The returned diff is
// raw, for secret detection; the stored copy is redacted.
func (s *Store) RecordSave(rel string) (content, diff string, ok bool) {
	if rel == "" || strings.HasPrefix(rel, ".duck/") || strings.HasPrefix(rel, ".git/") || IsSensitive(rel) {
		return "", "", false
	}
	data, err := os.ReadFile(filepath.Join(s.Root, rel))
	if err != nil || len(data) > 1<<20 || IsIgnored(s.Root, rel) {
		return "", "", false
	}
	content = string(data)
	before, seen := s.files[rel]
	if !seen {
		before = HeadVersion(s.Root, rel)
	}
	s.files[rel] = content
	if before == content {
		return content, "", false
	}
	diff = FileDiff(rel, before, content)
	s.Saves = append(s.Saves, Save{Path: rel, Diff: Redact(diff), Time: time.Now()})
	if len(s.Saves) > keepSaves {
		s.Saves = s.Saves[len(s.Saves)-keepSaves:]
	}
	return content, diff, true
}

// Expect records content a file is about to have, without treating it as a
// save: a patch the user approved is not their edit.
func (s *Store) Expect(rel, content string) {
	if rel != "" {
		s.files[rel] = content
	}
}

// Known is the last content of rel the store has seen.
func (s *Store) Known(rel string) (string, bool) {
	c, ok := s.files[rel]
	return c, ok
}

func (s *Store) AddError(text string) {
	text = Redact(strings.TrimSpace(text))
	if text == "" {
		return
	}
	s.Errors = append(s.Errors, text)
	if len(s.Errors) > keepErrors {
		s.Errors = s.Errors[len(s.Errors)-keepErrors:]
	}
}

func (s *Store) StartCommand(cmd string) {
	s.Command = Command{Cmd: cmd, Running: true}
	s.output = nil
}

// AddOutput appends command output and returns the complete new lines.
func (s *Store) AddOutput(data string) []string {
	data = Redact(StripANSI(data))
	data = strings.ReplaceAll(data, "\r\n", "\n")
	parts := strings.Split(data, "\n")
	var complete []string
	if n := len(s.output); n > 0 && !strings.HasSuffix(s.output[n-1], "\n") {
		// Continue the unfinished last line.
		parts[0] = s.output[n-1] + parts[0]
		s.output = s.output[:n-1]
	}
	for i, p := range parts {
		if i < len(parts)-1 {
			s.output = append(s.output, p+"\n")
			complete = append(complete, p)
		} else if p != "" {
			s.output = append(s.output, p)
		}
	}
	if len(s.output) > keepOutput {
		s.output = s.output[len(s.output)-keepOutput:]
	}
	return complete
}

// OutputTail is the last n lines of the current command's output.
func (s *Store) OutputTail(n int) string {
	lines := s.output
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.TrimRight(strings.Join(lines, ""), "\n")
}

func (s *Store) EndCommand(code int) {
	s.Command.Running = false
	s.Command.Code = code
	s.Command.Tail = s.OutputTail(80)
	s.Command.Ended = time.Now()
}

func (s *Store) AddExchange(q, a string) {
	s.History = append(s.History, Exchange{q, a})
	if len(s.History) > keepHistory {
		s.History = s.History[len(s.History)-keepHistory:]
	}
}

func (s *Store) AddRejection(reason string) {
	s.Rejections = append(s.Rejections, reason)
	if len(s.Rejections) > 5 {
		s.Rejections = s.Rejections[1:]
	}
}

func (s *Store) AddDismissal(text string) {
	s.Dismissals = append(s.Dismissals, text)
	if len(s.Dismissals) > 10 {
		s.Dismissals = s.Dismissals[1:]
	}
}

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07]*(\x07|\x1b\\)|\x1b[()][A-Z0-9]`)

func StripANSI(s string) string {
	s = ansiRe.ReplaceAllString(s, "")
	// Carriage-return progress bars: keep what follows the last \r on a line.
	if strings.Contains(s, "\r") {
		lines := strings.Split(s, "\n")
		for i, l := range lines {
			if j := strings.LastIndex(strings.TrimRight(l, "\r"), "\r"); j >= 0 {
				lines[i] = strings.TrimRight(l[j+1:], "\r")
			}
		}
		s = strings.Join(lines, "\n")
	}
	return s
}
