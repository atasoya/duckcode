package history

import (
	"testing"
	"time"

	"github.com/atasoya/duckcode/internal/rpc"
)

func TestStore(t *testing.T) {
	root := t.TempDir()
	s := Open(root)
	a, err := s.Start("ask", "why is   the\nbuild slow?", rpc.Turn{Kind: "ask", Question: "why?", Answer: "cache"})
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != 1 || a.Title != "why is the build slow?" {
		t.Fatalf("start: %+v", a)
	}
	w, _ := s.Start("write", "fix it", rpc.Turn{Kind: "write"})
	time.Sleep(5 * time.Millisecond)
	if _, err := s.Append(a.ID, rpc.Turn{Kind: "ask", Question: "and?", Answer: "more"}); err != nil {
		t.Fatal(err)
	}
	list := s.List()
	if len(list) != 2 || list[0].ID != a.ID || list[0].Turns != 2 {
		t.Fatalf("list: %+v", list)
	}
	if s.Latest("write") != w.ID || s.Latest("plan") != 0 {
		t.Fatal("latest")
	}
	// A reopened store keeps numbering after the highest id.
	if c, _ := Open(root).Start("plan", "p", rpc.Turn{}); c.ID != 3 {
		t.Fatalf("next id: %d", c.ID)
	}
	if err := s.Delete(a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(a.ID); err == nil {
		t.Fatal("deleted conversation still readable")
	}
	if _, err := s.Append(a.ID, rpc.Turn{}); err == nil {
		t.Fatal("append to deleted conversation")
	}
}
