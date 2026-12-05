package trigger

import (
	"testing"
	"time"
)

func TestRepeatedError(t *testing.T) {
	e := NewErrors()
	now := time.Now()
	line := "main.go:12: undefined: foo (attempt 1)"
	for i := 0; i < 2; i++ {
		if c := e.Lines([]string{line, "ok"}, now); c != nil {
			t.Fatal("too early")
		}
	}
	c := e.Lines([]string{"main.go:13: undefined: foo (attempt 3)"}, now)
	if c == nil || c.Kind != RepeatedError {
		t.Fatalf("want repeated error, got %+v", c)
	}
	if f := e.Flush("tail"); f == nil || f.Kind != ErrorsInOutput {
		t.Fatal("flush")
	}
	if e.Flush("tail") != nil {
		t.Fatal("flush twice")
	}
}

func TestIsErrorLine(t *testing.T) {
	for line, want := range map[string]bool{
		"--- FAIL: TestX (0.00s)":    true,
		"panic: runtime error":       true,
		"Tests: 0 failed, 12 passed": false,
		"ok  	pkg	0.1s":              false,
	} {
		if IsErrorLine(line) != want {
			t.Errorf("%q: want %v", line, want)
		}
	}
}

func TestOnExit(t *testing.T) {
	if c := OnExit("go test ./...", 1, "--- FAIL: TestX", false); c == nil || c.Kind != CommandFailed {
		t.Fatal("failure")
	}
	if c := OnExit("go test ./...", 0, "", true); c == nil || c.Kind != Progress {
		t.Fatal("progress after fix")
	}
	if OnExit("go build", 0, "", true) != nil {
		t.Fatal("non-test success is silent")
	}
}

func TestOnSave(t *testing.T) {
	noSecret := func(string) string { return "" }
	diff := "+++ b/a.go\n+x\n"
	cs := OnSave("a.go", "// 🦆 YOUR TURN: do it\n", "done\n", diff, []string{"b.go"}, noSecret)
	kinds := map[Kind]bool{}
	for _, c := range cs {
		kinds[c.Kind] = true
	}
	if !kinds[HoleFilled] || !kinds[Drift] || kinds[Edit] {
		t.Fatalf("kinds: %v", kinds)
	}
	cs = OnSave("src/b.go", "", "", diff, []string{"b.go"}, func(string) string { return "AKIA..." })
	if len(cs) != 1 || cs[0].Kind != Secret || !cs[0].RuleOnly {
		t.Fatalf("secret only: %+v", cs)
	}
}

func TestGate(t *testing.T) {
	g := NewGate()
	now := time.Now()
	c := Candidate{Kind: CommandFailed, Key: "k"}
	if !g.Allow(c, now) || g.Allow(c, now.Add(time.Minute)) || !g.Allow(c, now.Add(6*time.Minute)) {
		t.Fatal("cooldown")
	}
	g.Dismiss("k")
	if g.Allow(c, now.Add(time.Hour)) {
		t.Fatal("dismissed")
	}
}
