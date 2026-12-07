package patch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/atasoya/duckcode/internal/rpc"
)

const reply = `REASON: return 429 instead of 500 when limited
FILE: mw.go
<<<<<<< SEARCH
	if limited {
		return 500
	}
=======
	if limited {
		return 429
	}
>>>>>>> REPLACE
<<<<<<< SEARCH
func b() {}
=======
func b() { /* 🦆 YOUR TURN: write b */ }
>>>>>>> REPLACE
FILE: new.go
<<<<<<< SEARCH
=======
package x
>>>>>>> REPLACE
`

const base = "package x\n\nfunc a() int {\n\tif limited {\n\t\treturn 500\n\t}\n\treturn 200\n}\n\nfunc b() {}\n"

func setup(t *testing.T) string {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "mw.go"), []byte(base), 0o644)
	return dir
}

func TestBuildAndApply(t *testing.T) {
	dir := setup(t)
	reason, edits, err := ParseEdits(reply)
	if err != nil || reason != "return 429 instead of 500 when limited" || len(edits) != 3 {
		t.Fatalf("parse: %v %q %d", err, reason, len(edits))
	}
	p, err := Build(dir, reason, edits)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Files) != 2 || len(p.Files[0].Hunks) != 2 || p.Files[0].Hunks[0].Start != 4 {
		t.Fatalf("patch: %+v", p)
	}
	if p.Files[1].BaseHash != "" {
		t.Fatal("new file must have empty base hash")
	}

	// Accept only the first hunk.
	out, err := Apply([]byte(base), p.Files[0], []bool{true, false})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "return 429") || strings.Contains(string(out), "YOUR TURN") {
		t.Fatalf("partial apply:\n%s", out)
	}
	out, err = Apply([]byte(base), p.Files[0], nil)
	if err != nil || !strings.Contains(string(out), "YOUR TURN") {
		t.Fatalf("full apply: %v\n%s", err, out)
	}
	if out, err := Apply(nil, p.Files[1], nil); err != nil || string(out) != "package x\n" {
		t.Fatalf("new file: %v %q", err, out)
	}
}

// Edits that share a Start (several appends, or a new file's blocks) must land
// in the order the model wrote them, not reversed by the bottom-up apply.
func TestSharedStartKeepsOrder(t *testing.T) {
	dir := setup(t)
	// Two appends to an existing file.
	_, edits, err := ParseEdits(`REASON: append
FILE: mw.go
<<<<<<< SEARCH
=======
first-append
>>>>>>> REPLACE
<<<<<<< SEARCH
=======
second-append
>>>>>>> REPLACE
`)
	if err != nil {
		t.Fatal(err)
	}
	p, err := Build(dir, "append", edits)
	if err != nil {
		t.Fatal(err)
	}
	out, err := Apply([]byte(base), p.Files[0], nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "first-append\nsecond-append") {
		t.Fatalf("appends out of order:\n%s", out)
	}

	// Two blocks of a new file.
	_, edits, err = ParseEdits(`REASON: new
FILE: new.go
<<<<<<< SEARCH
=======
package x
import "y"
>>>>>>> REPLACE
<<<<<<< SEARCH
=======
func main() {}
>>>>>>> REPLACE
`)
	if err != nil {
		t.Fatal(err)
	}
	p, err = Build(dir, "new", edits)
	if err != nil {
		t.Fatal(err)
	}
	out, err = Apply(nil, p.Files[0], nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "package x\nimport \"y\"\nfunc main() {}\n" {
		t.Fatalf("new file blocks out of order:\n%q", out)
	}
}

func TestStaleRefused(t *testing.T) {
	dir := setup(t)
	_, edits, _ := ParseEdits(reply)
	p, err := Build(dir, "", edits)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply([]byte(base+"// edited\n"), p.Files[0], nil); err != ErrStale {
		t.Fatalf("want ErrStale, got %v", err)
	}
	if _, err := Apply([]byte("exists\n"), p.Files[1], nil); err != ErrStale {
		t.Fatalf("new file that now exists: want ErrStale, got %v", err)
	}
}

func TestBuildErrors(t *testing.T) {
	dir := setup(t)
	os.WriteFile(filepath.Join(dir, "dup.go"), []byte("x()\nx()\n"), 0o644)
	for name, e := range map[string]Edit{
		"missing":   {File: "mw.go", Search: "nope", Replace: "x"},
		"ambiguous": {File: "dup.go", Search: "x()", Replace: "y()"},
		"escape":    {File: "../x.go", Search: "", Replace: "x"},
		"no file":   {File: "gone.go", Search: "a", Replace: "b"},
	} {
		if _, err := Build(dir, "", []Edit{e}); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestPrepare(t *testing.T) {
	dir := setup(t)
	reason, edits, err := ParseEdits(reply)
	if err != nil {
		t.Fatal(err)
	}
	p, err := Build(dir, reason, edits)
	if err != nil {
		t.Fatal(err)
	}
	p.Files = append(p.Files, rpcFileOutside())
	accepted := make([][]bool, len(p.Files))
	for i, f := range p.Files {
		accepted[i] = make([]bool, len(f.Hunks))
		for j := range accepted[i] {
			accepted[i][j] = true
		}
	}
	accepted[1][0] = false // new.go untouched
	writes, refused, err := Prepare(dir, p, accepted)
	if err != nil {
		t.Fatal(err)
	}
	if len(writes) != 1 || writes[0].Path != filepath.Join(dir, "mw.go") || !strings.Contains(string(writes[0].Content), "return 429") {
		t.Fatalf("writes: %+v", writes)
	}
	if len(refused) != 1 || !strings.Contains(refused[0], "outside the repo") {
		t.Fatalf("refused: %v", refused)
	}
	if got := Applied(writes); len(got.Files) != 1 {
		t.Fatalf("applied: %+v", got)
	}
}

func rpcFileOutside() rpc.FilePatch {
	return rpc.FilePatch{Path: "../escape.go", Hunks: []rpc.Hunk{{Start: 1, NewLines: []string{"x"}}}}
}
