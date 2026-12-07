// Package patch turns the model's proposed edits into patches with base-file
// hashes. It never writes files: Apply returns new contents, and clients
// write them after the user approves.
package patch

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	duckctx "github.com/atasoya/duckcode/internal/context"
	"github.com/atasoya/duckcode/internal/rpc"
)

// Edit is one search/replace block from the model.
type Edit struct {
	File    string
	Search  string
	Replace string
}

const (
	searchMark  = "<<<<<<< SEARCH"
	dividerMark = "======="
	replaceMark = ">>>>>>> REPLACE"
)

// ParseEdits reads the write prompt's output format:
//
//	REASON: one line
//	FILE: path
//	<<<<<<< SEARCH
//	old lines
//	=======
//	new lines
//	>>>>>>> REPLACE
func ParseEdits(out string) (reason string, edits []Edit, err error) {
	var file string
	lines := strings.Split(out, "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimRight(lines[i], "\r")
		switch {
		case strings.HasPrefix(line, "REASON:") && reason == "":
			reason = strings.TrimSpace(strings.TrimPrefix(line, "REASON:"))
		case strings.HasPrefix(line, "FILE:"):
			file = strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "FILE:")), "`")
		case strings.TrimSpace(line) == searchMark:
			if file == "" {
				return "", nil, errors.New("edit block without a FILE: line")
			}
			var search, replace []string
			cur := &search
			closed := false
			for i++; i < len(lines); i++ {
				l := strings.TrimRight(lines[i], "\r")
				if l == dividerMark && cur == &search {
					cur = &replace
					continue
				}
				if l == replaceMark {
					closed = true
					break
				}
				*cur = append(*cur, l)
			}
			if !closed || cur != &replace {
				return "", nil, fmt.Errorf("unterminated edit block for %s", file)
			}
			edits = append(edits, Edit{File: file, Search: strings.Join(search, "\n"), Replace: strings.Join(replace, "\n")})
		}
	}
	if len(edits) == 0 {
		return reason, nil, errors.New("no edits found in the reply")
	}
	return reason, edits, nil
}

func Hash(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// Lines splits file content into lines without the final newline.
func Lines(content string) []string {
	if content == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(content, "\n"), "\n")
}

// Build reads the files the edits touch and turns the edits into a patch.
// Paths are relative to root and may not leave it.
func Build(root, reason string, edits []Edit) (rpc.Patch, error) {
	p := rpc.Patch{Reason: reason}
	byFile := map[string][]Edit{}
	var order []string
	for _, e := range edits {
		clean := filepath.Clean(e.File)
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
			return p, fmt.Errorf("%s is outside the repo", e.File)
		}
		if _, ok := byFile[clean]; !ok {
			order = append(order, clean)
		}
		byFile[clean] = append(byFile[clean], e)
	}
	for _, file := range order {
		fp := rpc.FilePatch{Path: file}
		data, err := os.ReadFile(filepath.Join(root, file))
		exists := err == nil
		if err != nil && !os.IsNotExist(err) {
			return p, err
		}
		if exists {
			fp.BaseHash = Hash(data)
		}
		lines := Lines(string(data))
		for _, e := range byFile[file] {
			h, err := locate(lines, e, exists)
			if err != nil {
				return p, fmt.Errorf("%s: %w", file, err)
			}
			fp.Hunks = append(fp.Hunks, h)
		}
		// Stable so edits sharing a Start (several appends, or a new file's
		// blocks) keep the order the model wrote them.
		sort.SliceStable(fp.Hunks, func(i, j int) bool { return fp.Hunks[i].Start < fp.Hunks[j].Start })
		for i := 1; i < len(fp.Hunks); i++ {
			prev := fp.Hunks[i-1]
			if prev.Start+len(prev.OldLines) > fp.Hunks[i].Start {
				return p, fmt.Errorf("%s: edits overlap near line %d", file, fp.Hunks[i].Start)
			}
		}
		p.Files = append(p.Files, fp)
	}
	return p, nil
}

func locate(lines []string, e Edit, exists bool) (rpc.Hunk, error) {
	newLines := Lines(e.Replace + "\n")
	if e.Replace == "" {
		newLines = nil
	}
	if e.Search == "" {
		if !exists || len(lines) == 0 {
			return rpc.Hunk{Start: 1, NewLines: newLines}, nil
		}
		// Empty search on an existing file appends.
		return rpc.Hunk{Start: len(lines) + 1, NewLines: newLines}, nil
	}
	if !exists {
		return rpc.Hunk{}, errors.New("file does not exist, but the edit searches for text in it")
	}
	old := Lines(e.Search + "\n")
	for _, eq := range []func(a, b string) bool{
		func(a, b string) bool { return a == b },
		func(a, b string) bool { return strings.TrimRight(a, " \t") == strings.TrimRight(b, " \t") },
	} {
		var found []int
		for i := 0; i+len(old) <= len(lines); i++ {
			match := true
			for j := range old {
				if !eq(lines[i+j], old[j]) {
					match = false
					break
				}
			}
			if match {
				found = append(found, i)
			}
		}
		switch len(found) {
		case 0:
			continue
		case 1:
			i := found[0]
			return rpc.Hunk{Start: i + 1, OldLines: append([]string(nil), lines[i:i+len(old)]...), NewLines: newLines}, nil
		default:
			return rpc.Hunk{}, fmt.Errorf("search text matches %d places; it must match one:\n%s", len(found), e.Search)
		}
	}
	return rpc.Hunk{}, fmt.Errorf("search text not found:\n%s", e.Search)
}

// ErrStale means the file changed after the patch was proposed.
var ErrStale = errors.New("file changed since the patch was proposed; ask for a new one")

// Apply returns content with the accepted hunks applied. current is nil when
// the file does not exist. It refuses when current does not match the base hash.
func Apply(current []byte, fp rpc.FilePatch, accept []bool) ([]byte, error) {
	if fp.BaseHash == "" {
		if current != nil {
			return nil, ErrStale
		}
	} else if current == nil || Hash(current) != fp.BaseHash {
		return nil, ErrStale
	}
	lines := Lines(string(current))
	idx := make([]int, 0, len(fp.Hunks))
	for i := range fp.Hunks {
		if accept == nil || (i < len(accept) && accept[i]) {
			idx = append(idx, i)
		}
	}
	// Bottom-up keeps earlier hunks' line numbers valid. Edits sharing a Start
	// (several appends, or a new file's blocks) are applied last-edited-first,
	// so they land in the order the model wrote them.
	sort.Slice(idx, func(a, b int) bool {
		ha, hb := fp.Hunks[idx[a]], fp.Hunks[idx[b]]
		if ha.Start != hb.Start {
			return ha.Start > hb.Start
		}
		return idx[a] > idx[b]
	})
	for _, i := range idx {
		h := fp.Hunks[i]
		start := h.Start - 1
		if start < 0 || start+len(h.OldLines) > len(lines) {
			return nil, ErrStale
		}
		for j, l := range h.OldLines {
			if lines[start+j] != l {
				return nil, ErrStale
			}
		}
		rest := append([]string(nil), lines[start+len(h.OldLines):]...)
		lines = append(append(lines[:start], h.NewLines...), rest...)
	}
	if len(lines) == 0 {
		return []byte{}, nil
	}
	return []byte(strings.Join(lines, "\n") + "\n"), nil
}

// Render shows one hunk as a small diff for terminals.
func Render(path string, h rpc.Hunk) string {
	var b strings.Builder
	fmt.Fprintf(&b, "@@ %s:%d @@\n", path, h.Start)
	for _, l := range h.OldLines {
		b.WriteString("-" + l + "\n")
	}
	for _, l := range h.NewLines {
		b.WriteString("+" + l + "\n")
	}
	return b.String()
}

// Write is one file a reviewed patch will write.
type Write struct {
	Path    string // absolute
	Content []byte
	Mode    os.FileMode
}

// Save writes the file, creating its directory.
func (w Write) Save() error {
	if err := os.MkdirAll(filepath.Dir(w.Path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(w.Path, w.Content, w.Mode)
}

// Prepare applies the accepted hunks of p to the files under root, in memory.
// Files outside root and stale files are refused, with a reason each; the
// rest come back as writes for the client to save.
func Prepare(root string, p rpc.Patch, accepted [][]bool) (writes []Write, refused []string, err error) {
	for fi, f := range p.Files {
		touched := false
		for _, a := range accepted[fi] {
			touched = touched || a
		}
		if !touched {
			continue
		}
		// The patch came over RPC; keep its paths inside the repo.
		rel := duckctx.Rel(root, f.Path)
		if rel == "" {
			refused = append(refused, fmt.Sprintf("%s: outside the repo", f.Path))
			continue
		}
		path := filepath.Join(root, rel)
		current, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			current = nil
		} else if err != nil {
			return nil, nil, err
		}
		out, err := Apply(current, f, accepted[fi])
		if err != nil {
			refused = append(refused, fmt.Sprintf("%s: %v", rel, err))
			continue
		}
		mode := os.FileMode(0o644)
		if info, err := os.Stat(path); err == nil {
			mode = info.Mode()
		}
		writes = append(writes, Write{Path: path, Content: out, Mode: mode})
	}
	return writes, refused, nil
}

// Applied is what the daemon is told before the writes are saved, so it does
// not mistake them for the user's edits.
func Applied(writes []Write) rpc.AppliedParams {
	var a rpc.AppliedParams
	for _, w := range writes {
		a.Files = append(a.Files, rpc.AppliedFile{Path: w.Path, Content: string(w.Content)})
	}
	return a
}
