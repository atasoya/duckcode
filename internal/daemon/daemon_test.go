package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/atasoya/duckcode/internal/patch"
	"github.com/atasoya/duckcode/internal/rpc"
)

// fakeProvider speaks the streaming Messages API and picks a canned reply by
// which prompt it was sent.
type fakeProvider struct {
	mu       sync.Mutex
	requests []string
}

func (f *fakeProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.requests = append(f.requests, string(body))
	f.mu.Unlock()
	if r.Header.Get("x-api-key") != "test-key" {
		w.WriteHeader(401)
		io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"bad key"}}`)
		return
	}
	s := string(body)
	reply := "The answer is 42."
	switch {
	case strings.Contains(s, "You are the triage step"):
		reply = `{"speak": true, "severity": "blocker", "reason": "test fails"}`
	case strings.Contains(s, "You decided to say something"):
		reply = `{"title": "TestAdd fails: off by one", "body": "add returns a-b.", "severity": "blocker", "file": "main.go", "line": 3, "step": 0}`
	case strings.Contains(s, "Propose code for the target"):
		reply = "REASON: fix add\nFILE: main.go\n<<<<<<< SEARCH\n\treturn a - b\n=======\n\treturn a + b\n>>>>>>> REPLACE\n"
	case strings.Contains(s, "ask the 2 to 4 questions"):
		reply = `["Per key or per IP?", "Single instance?"]`
	case strings.Contains(s, "Draft a plan"):
		reply = "# Rate limiting\nstatus: active\n\n## Goal\nLimit.\n\n## Steps\n- [ ] 1. Bucket in `main.go` — you\n"
	}
	if !strings.Contains(s, `"stream":true`) {
		data, _ := json.Marshal(map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "model": "fake",
			"content": []map[string]string{{"type": "text", "text": reply}}, "stop_reason": "end_turn",
			"usage": map[string]int{"input_tokens": 1, "output_tokens": 1}})
		w.Header().Set("Content-Type", "application/json")
		w.Write(data)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	ev := func(name, data string) { fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data) }
	ev("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"fake","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}}`)
	ev("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
	for _, chunk := range []string{reply[:len(reply)/2], reply[len(reply)/2:]} {
		data, _ := json.Marshal(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]string{"type": "text_delta", "text": chunk}})
		ev("content_block_delta", string(data))
	}
	ev("content_block_stop", `{"type":"content_block_stop","index":0}`)
	ev("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}`)
	ev("message_stop", `{"type":"message_stop"}`)
}

func run(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
}

const mainGo = "package main\n\nfunc add(a, b int) int {\n\treturn a - b\n}\n"

func startDaemon(t *testing.T) (string, *rpc.Client, *fakeProvider) {
	fake := &fakeProvider{}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)

	cfgDir := t.TempDir()
	os.MkdirAll(filepath.Join(cfgDir, "duck"), 0o755)
	os.WriteFile(filepath.Join(cfgDir, "duck", "config.toml"), []byte(fmt.Sprintf(`default = "fake"
[providers.fake]
base_url = %q
api_key_env = "DUCK_TEST_KEY"
triage_model = "fake-small"
review_model = "fake-big"
`, srv.URL)), 0o644)
	t.Setenv("XDG_CONFIG_HOME", cfgDir)
	t.Setenv("DUCK_TEST_KEY", "test-key")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("DEEPSEEK_API_KEY", "")
	t.Setenv("MIMO_API_KEY", "")

	root, err := os.MkdirTemp("", "dk")
	if err != nil {
		t.Fatal(err)
	}
	root, _ = filepath.EvalSymlinks(root)
	t.Cleanup(func() { os.RemoveAll(root) })
	run(t, root, "git", "init", "-q")
	os.WriteFile(filepath.Join(root, "main.go"), []byte(mainGo), 0o644)
	run(t, root, "git", "add", ".")
	run(t, root, "git", "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-qm", "init")

	go func() {
		if err := Run(root); err != nil {
			t.Errorf("daemon: %v", err)
		}
	}()
	sock := rpc.SocketPath(root)
	for i := 0; ; i++ {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		if i > 100 {
			t.Fatal("daemon did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	c, err := rpc.Dial(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return root, c, fake
}

func TestDaemonEndToEnd(t *testing.T) {
	root, c, fake := startDaemon(t)

	// Ask streams the answer and sends the uncommitted diff as context.
	os.WriteFile(filepath.Join(root, "main.go"), []byte(mainGo+"// wip\n"), 0o644)
	var streamed strings.Builder
	var res rpc.AskResult
	if err := c.Call("ask", rpc.AskParams{Question: "why does add fail?"}, &res, func(s string) { streamed.WriteString(s) }); err != nil {
		t.Fatal(err)
	}
	if streamed.String() != "The answer is 42." || res.Answer != streamed.String() || res.Conversation == 0 {
		t.Fatalf("ask: %q %+v", streamed.String(), res)
	}
	last := fake.requests[len(fake.requests)-1]
	if !strings.Contains(last, "why does add fail?") || !strings.Contains(last, "// wip") || !strings.Contains(last, "fake-big") {
		t.Fatalf("ask request missing context: %s", last)
	}
	// Continuing the conversation sends its earlier turns; a new one does not.
	var res2 rpc.AskResult
	if err := c.Call("ask", rpc.AskParams{Question: "and the fix?", Conversation: res.Conversation}, &res2, nil); err != nil {
		t.Fatal(err)
	}
	if last := fake.requests[len(fake.requests)-1]; res2.Conversation != res.Conversation || !strings.Contains(last, "User: why does add fail?") {
		t.Fatalf("continue: %+v", res2)
	}
	var fresh rpc.AskResult
	c.Call("ask", rpc.AskParams{Question: "unrelated"}, &fresh, nil)
	if last := fake.requests[len(fake.requests)-1]; fresh.Conversation == res.Conversation || strings.Contains(last, "why does add fail?") {
		t.Fatalf("new conversation leaked context: %+v", fresh)
	}
	var conv rpc.Conversation
	if err := c.Call("history.get", rpc.HistoryParams{ID: res.Conversation}, &conv, nil); err != nil || len(conv.Turns) != 2 || conv.Title != "why does add fail?" {
		t.Fatalf("history.get: %v %+v", err, conv)
	}
	os.WriteFile(filepath.Join(root, "main.go"), []byte(mainGo), 0o644)

	// Write returns a patch with the base hash; a stale file is refused.
	var p rpc.Patch
	if err := c.Call("write", rpc.WriteParams{Target: "fix add", Files: []string{filepath.Join(root, "main.go")}}, &p, nil); err != nil {
		t.Fatal(err)
	}
	if p.ID == 0 || len(p.Files) != 1 || p.Files[0].BaseHash != patch.Hash([]byte(mainGo)) {
		t.Fatalf("patch: %+v", p)
	}
	out, err := patch.Apply([]byte(mainGo), p.Files[0], nil)
	if err != nil || !strings.Contains(string(out), "return a + b") {
		t.Fatalf("apply: %v %s", err, out)
	}
	if _, err := patch.Apply([]byte(mainGo+"\n"), p.Files[0], nil); err != patch.ErrStale {
		t.Fatalf("stale: %v", err)
	}
	// The request and its outcome are recorded in history.
	c.Call("patch.applied", rpc.AppliedParams{ID: p.ID, Files: []rpc.AppliedFile{{Path: filepath.Join(root, "main.go"), Content: string(out)}}}, nil, nil)
	if err := c.Call("history.get", rpc.HistoryParams{ID: p.Conversation}, &conv, nil); err != nil || conv.Kind != "write" || len(conv.Turns) != 2 || conv.Turns[1].Answer != "Applied: main.go" {
		t.Fatalf("write history: %v %+v", err, conv)
	}
	var list []rpc.ConversationInfo
	if c.Call("history.list", nil, &list, nil); len(list) != 3 || list[0].ID != p.Conversation {
		t.Fatalf("history.list: %+v", list)
	}

	// Watching: a failing test goes through triage and lands in the inbox.
	sub, err := c.Stream("subscribe", nil)
	if err != nil {
		t.Fatal(err)
	}
	<-sub // initial inbox state
	c.Notify("event.start", rpc.CommandEvent{Cmd: "go test ./..."})
	c.Notify("event.output", rpc.CommandEvent{Data: "--- FAIL: TestAdd (0.00s)\r\n    main_test.go:6: got -1\r\nFAIL\r\n"})
	c.Notify("event.exit", rpc.CommandEvent{Cmd: "go test ./...", Code: 1})
	var item *rpc.Item
	var triagedKey string
	timeout := time.After(10 * time.Second)
	for item == nil || triagedKey == "" {
		select {
		case m := <-sub:
			var ev struct {
				New *rpc.Item `json:"new"`
				Key string    `json:"key"`
			}
			json.Unmarshal(m.Result, &ev)
			if m.Event == "inbox" && ev.New != nil {
				item = ev.New
			}
			if m.Event == "triaged" {
				triagedKey = ev.Key
			}
		case <-timeout:
			t.Fatalf("no comment from watching (item=%v triaged=%q)", item, triagedKey)
		}
	}
	if item.Severity != rpc.Blocker || item.File != "main.go" || !strings.HasPrefix(triagedKey, "exit:go test ./...:") {
		t.Fatalf("item: %+v key %q", item, triagedKey)
	}
	for _, r := range fake.requests {
		if strings.Contains(r, "You decided to say something") && strings.Contains(r, "\"model\":\"fake-small\"") {
			t.Fatal("comment must use the review model")
		}
	}

	// A saved secret is a rule-only blocker that interrupts.
	os.WriteFile(filepath.Join(root, "conf.go"), []byte("package main\n\nconst key = \"AKIAABCDEFGHIJKLMNOP\"\n"), 0o644)
	c.Notify("event.save", rpc.SaveEvent{Path: filepath.Join(root, "conf.go")})
	timeout = time.After(5 * time.Second)
	for {
		select {
		case m := <-sub:
			var ev struct {
				New *rpc.Item `json:"new"`
			}
			json.Unmarshal(m.Result, &ev)
			if ev.New != nil && ev.New.Kind == "comment" && ev.New.Interrupt {
				if ev.New.Line != 3 {
					t.Fatalf("secret line: %+v", ev.New)
				}
				goto planning
			}
		case <-timeout:
			logData, _ := os.ReadFile(filepath.Join(root, ".duck", "daemon.log"))
			var st rpc.StatusResult
			stErr := c.Call("status", nil, &st, nil)
			t.Fatalf("no secret warning; status=%+v %v\n%s", st, stErr, logData)
		}
	}

planning:
	for _, r := range fake.requests {
		if strings.Contains(r, "AKIAABCDEFGHIJKLMNOP") {
			t.Fatal("secret was sent to the provider")
		}
	}
	var qs rpc.PlanQuestionsResult
	if err := c.Call("plan.questions", rpc.PlanQuestionsParams{Goal: "add rate limiting"}, &qs, nil); err != nil || len(qs.Questions) != 2 {
		t.Fatalf("questions: %v %v", err, qs)
	}
	var draft rpc.PlanResult
	if err := c.Call("plan.draft", rpc.PlanDraftParams{Goal: "add rate limiting"}, &draft, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(draft.Path, ".duck/plans/rate-limiting.md") || !strings.HasPrefix(draft.Plan, "# Rate limiting") {
		t.Fatalf("draft: %+v", draft)
	}
	if _, err := os.Stat(draft.Path); !os.IsNotExist(err) {
		t.Fatal("the daemon must not write the plan; the client does after approval")
	}

	// Dismissing removes the item and suppresses its key.
	if err := c.Call("inbox.dismiss", rpc.DismissParams{ID: item.ID, Reason: "known"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	var inbox rpc.InboxResult
	c.Call("inbox.list", nil, &inbox, nil)
	for _, it := range inbox.Items {
		if it.ID == item.ID {
			t.Fatal("dismissed item still listed")
		}
	}
}

func TestBadKeyIsExplained(t *testing.T) {
	_, c, _ := startDaemon(t)
	t.Setenv("DUCK_TEST_KEY", "wrong")
	err := c.Call("ask", rpc.AskParams{Question: "hi"}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "check api_key_env") {
		t.Fatalf("want key advice, got %v", err)
	}
}

// Everything that reaches the provider is redacted, including the repo's own
// DUCK.md conventions and the text the user types.
func TestSecretsAreRedactedEverywhere(t *testing.T) {
	root, c, fake := startDaemon(t)
	os.WriteFile(filepath.Join(root, "DUCK.md"), []byte("Deploy key: AKIAABCDEFGHIJKLMNOP\n"), 0o644)
	if err := c.Call("ask", rpc.AskParams{Question: "why is AKIAABCDEFGHIJKLMNOP failing?"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	var plan rpc.PlanQuestionsResult
	c.Call("plan.questions", rpc.PlanQuestionsParams{Goal: "rotate AKIAABCDEFGHIJKLMNOP"}, &plan, nil)
	for _, r := range fake.requests {
		if strings.Contains(r, "AKIAABCDEFGHIJKLMNOP") {
			t.Fatal("secret was sent to the provider")
		}
	}
}

// A command the user runs from the TUI streams its output back, and the duck
// sees its output and exit code on the next question.
func TestRunCommandGoesToTheDuck(t *testing.T) {
	_, c, fake := startDaemon(t)
	var out strings.Builder
	var res rpc.RunResult
	if err := c.Call("run", rpc.RunParams{Command: "echo hello-from-run; exit 3"}, &res, func(s string) { out.WriteString(s) }); err != nil {
		t.Fatal(err)
	}
	if res.Code != 3 || !strings.Contains(out.String(), "hello-from-run") {
		t.Fatalf("run: code %d output %q", res.Code, out.String())
	}
	var ask rpc.AskResult
	if err := c.Call("ask", rpc.AskParams{Question: "what happened?"}, &ask, nil); err != nil {
		t.Fatal(err)
	}
	last := fake.requests[len(fake.requests)-1]
	if !strings.Contains(last, "hello-from-run") || !strings.Contains(last, "exited with code 3") {
		t.Fatalf("the duck did not see the command: %s", last)
	}
}
