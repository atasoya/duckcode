package plan

import (
	"strings"
	"testing"
)

const sample = "# Rate limiting for public API\nstatus: active\n\n## Goal\nProtect /api/*.\n\n## Steps\n- [x] 1. Token bucket in `src/ratelimit.ts` + unit tests — you\n- [ ] 2. Middleware on /api/*, return 429 + Retry-After — pair\n- [ ] 3. Config via env (RATE_LIMIT_RPM) — duck\n"

func TestParse(t *testing.T) {
	p := Parse(sample)
	if p.Title != "Rate limiting for public API" || p.Status != "active" {
		t.Fatalf("title/status: %q %q", p.Title, p.Status)
	}
	if len(p.Steps) != 3 {
		t.Fatalf("steps: %d", len(p.Steps))
	}
	s := p.Steps[0]
	if !s.Done || s.Num != 1 || s.Owner != "you" || s.Text != "Token bucket in `src/ratelimit.ts` + unit tests" {
		t.Fatalf("step 1: %+v", s)
	}
	if next, _ := p.NextStep(); next.Num != 2 || next.Owner != "pair" {
		t.Fatalf("next: %+v", next)
	}
	if f := p.Files(); len(f) != 1 || f[0] != "src/ratelimit.ts" {
		t.Fatalf("files: %v", f)
	}
}

func TestTickAndOwner(t *testing.T) {
	out, err := Tick(sample, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "- [x] 2. Middleware on /api/*, return 429 + Retry-After — pair") {
		t.Fatalf("tick:\n%s", out)
	}
	if _, err := Tick(sample, 9); err == nil {
		t.Fatal("expected error for missing step")
	}
	out, err = SetOwner(sample, 3, "you")
	if err != nil || !strings.Contains(out, "- [ ] 3. Config via env (RATE_LIMIT_RPM) — you") {
		t.Fatalf("owner: %v\n%s", err, out)
	}
	if _, err := SetOwner(sample, 3, "bob"); err == nil {
		t.Fatal("expected error for bad owner")
	}
	if !strings.Contains(Deactivate(sample), "status: done") {
		t.Fatal("deactivate")
	}
}

func TestSetDoneAndStatus(t *testing.T) {
	out, err := SetDone(sample, 1, false)
	if err != nil || Parse(out).Steps[0].Done {
		t.Fatalf("untick: %v\n%s", err, out)
	}
	if got := Parse(SetStatus(sample, "done")).Status; got != "done" {
		t.Fatalf("status: %q", got)
	}
	if got := Parse(SetStatus("# T\n\n## Steps\n", "active")).Status; got != "active" {
		t.Fatalf("added status: %q", got)
	}
}

func TestSaveKeepsOneActive(t *testing.T) {
	root := t.TempDir()
	old := PathFor(root, "Old")
	if err := Save(root, old, "# Old\nstatus: active\n"); err != nil {
		t.Fatal(err)
	}
	next := PathFor(root, "New")
	if err := Save(root, next, "# New\nstatus: done\n"); err != nil {
		t.Fatal(err)
	}
	if path, _ := Active(root); path != next {
		t.Fatalf("active: %s", path)
	}
	for _, p := range List(root) {
		if p.Path == old && p.Status != "done" {
			t.Fatalf("old plan still %s", p.Status)
		}
	}
}
