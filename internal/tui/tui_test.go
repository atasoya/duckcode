package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/atasoya/duckcode/internal/rpc"
)

func TestPasteGoesIntoTheDuckInput(t *testing.T) {
	m := newModel(&session{root: t.TempDir()})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.tab = tabAsk
	m.Update(tea.PasteMsg{Content: "why does add fail?"})
	if got := m.panes[tabAsk].(*askPane).input.Value(); got != "why does add fail?" {
		t.Fatalf("pasted text not in the Ask input: %q", got)
	}
}

func TestPatchArrivesAsMenu(t *testing.T) {
	p := newWrite()
	pt := rpc.Patch{ID: 1, Reason: "fix add", Files: []rpc.FilePatch{{
		Path:  "main.go",
		Hunks: []rpc.Hunk{{Start: 3, OldLines: []string{"\treturn a - b"}, NewLines: []string{"\treturn a + b"}}},
	}}}
	p.startReview(pt)
	if p.stage != writeMenu {
		t.Fatalf("stage %d, want the menu", p.stage)
	}
	p.menuKey(nil, tea.KeyPressMsg{Code: 'e'})
	if p.stage != writeReview {
		t.Fatalf("e should open hunk review, stage %d", p.stage)
	}
}

func TestDeltasAreBatched(t *testing.T) {
	var sent []string
	b := &deltaBatch{send: func(s string) { sent = append(sent, s) }}
	b.add("a")
	b.add("b")
	b.add("c")
	b.close()
	if len(sent) != 1 || sent[0] != "abc" {
		t.Fatalf("want one batch abc, got %q", sent)
	}
	if !strings.HasPrefix(sent[0], "a") {
		t.Fatal("order lost")
	}
}
