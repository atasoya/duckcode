package llm

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeClaude installs a `claude` script on PATH that records its stdin and
// arguments, then prints body as stream-json.
func fakeClaude(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n/bin/cat > " + filepath.Join(dir, "stdin") + "\nprintf '%s\\n' \"$@\" > " +
		filepath.Join(dir, "args") + "\n/bin/cat <<'EOF_JSON'\n" + body + "\nEOF_JSON\n"
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	return dir
}

func TestClaudeCodeProviderStreamsText(t *testing.T) {
	dir := fakeClaude(t, `{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hel"}}}
{"type":"system","subtype":"hook_started"}
{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"lo"}}}
{"type":"result","subtype":"success","is_error":false,"result":"hello"}`)
	c, err := NewClient("sub", Provider{Via: viaClaudeCode, TriageModel: "haiku", ReviewModel: "sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	var streamed strings.Builder
	out, err := c.Stream(context.Background(), Review, "be terse", "the question", func(s string) { streamed.WriteString(s) })
	if err != nil || out != "hello" || streamed.String() != "hello" {
		t.Fatalf("out %q streamed %q err %v", out, streamed.String(), err)
	}
	stdin, _ := os.ReadFile(filepath.Join(dir, "stdin"))
	if string(stdin) != "the question" {
		t.Fatalf("prompt went to stdin as %q", stdin)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	for _, want := range []string{"sonnet", "--tools", "--setting-sources", "be terse"} {
		if !strings.Contains(string(args), want) {
			t.Fatalf("args missing %q:\n%s", want, args)
		}
	}
}

func TestClaudeCodeProviderReportsFailure(t *testing.T) {
	fakeClaude(t, `{"type":"result","subtype":"error","is_error":true,"result":"Not logged in"}`)
	c, err := NewClient("sub", Provider{Via: viaClaudeCode, TriageModel: "haiku", ReviewModel: "sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Stream(context.Background(), Triage, "s", "u", nil); err == nil || !strings.Contains(err.Error(), "Not logged in") {
		t.Fatalf("want the CLI's message, got %v", err)
	}
}

func TestClaudeCodeNeedsTheCLI(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if err := (Provider{Via: viaClaudeCode, TriageModel: "haiku", ReviewModel: "sonnet"}).Validate(); err != errNoCLI {
		t.Fatalf("want errNoCLI, got %v", err)
	}
}
