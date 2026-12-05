package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	duckctx "github.com/atasoya/duckcode/internal/context"
	"github.com/atasoya/duckcode/internal/patch"
	"github.com/atasoya/duckcode/internal/rpc"
)

func cmdWrite(args []string) error {
	fs := flag.NewFlagSet("write", flag.ExitOnError)
	var files stringList
	fs.Var(&files, "file", "file the change is about (repeatable)")
	about := fs.Int("about", 0, "fix inbox item N")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	target := strings.Join(pos, " ")
	if target == "" && *about == 0 {
		return errors.New(`usage: duck write "<target>"   (e.g. "step 2", "next", or a description)`)
	}
	c, err := dial()
	if err != nil {
		return err
	}
	defer c.Close()
	fmt.Println(dim("🦆 writing…"))
	var p rpc.Patch
	if err := c.Call("write", rpc.WriteParams{Target: target, Files: absAll(files), About: *about}, &p, nil); err != nil {
		return err
	}
	accepted, reasons := review(&p)
	if len(reasons) > 0 {
		c.Call("patch.reject", rpc.RejectParams{ID: p.ID, Reason: strings.Join(reasons, "; ")}, nil, nil)
	}
	return applyAccepted(c, p, accepted)
}

// review walks the user through each hunk. It returns which hunks were
// accepted per file, and any rejection reasons.
func review(p *rpc.Patch) ([][]bool, []string) {
	fmt.Printf("\n%s %s\n", bold("Reason:"), p.Reason)
	accepted := make([][]bool, len(p.Files))
	var reasons []string
	all := false
	for fi := range p.Files {
		f := &p.Files[fi]
		accepted[fi] = make([]bool, len(f.Hunks))
		for hi := range f.Hunks {
			if all {
				accepted[fi][hi] = true
				continue
			}
		ask:
			fmt.Print("\n" + colorDiff(patch.Render(f.Path, f.Hunks[hi])))
			switch prompt(fmt.Sprintf("Accept hunk %d/%d of %s? [y]es [n]o [e]dit [a]ll [q]uit ", hi+1, len(f.Hunks), f.Path)) {
			case "y", "Y":
				accepted[fi][hi] = true
			case "a", "A":
				accepted[fi][hi] = true
				all = true
			case "e", "E":
				lines, err := editLines(f.Hunks[hi].NewLines, f.Path)
				if err != nil {
					fmt.Println(red(err.Error()))
					goto ask
				}
				f.Hunks[hi].NewLines = lines
				goto ask
			case "q", "Q":
				return accepted, append(reasons, "user stopped reviewing")
			case "n", "N":
				if r := prompt("Why? (optional, helps the duck) "); r != "" {
					reasons = append(reasons, fmt.Sprintf("%s:%d: %s", f.Path, f.Hunks[hi].Start, r))
				}
			default:
				goto ask
			}
		}
	}
	return accepted, reasons
}

func colorDiff(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		switch {
		case strings.HasPrefix(l, "@@"):
			lines[i] = paint("36", l)
		case strings.HasPrefix(l, "-"):
			lines[i] = red(l)
		case strings.HasPrefix(l, "+"):
			lines[i] = green(l)
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

// editLines opens the hunk's new lines in $EDITOR.
func editLines(lines []string, path string) ([]string, error) {
	tmp, err := os.CreateTemp("", "duck-hunk-*"+filepath.Ext(path))
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	tmp.WriteString(strings.Join(lines, "\n") + "\n")
	tmp.Close()
	editor := os.Getenv("VISUAL")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	if editor == "" {
		editor = "vi"
	}
	cmd := exec.Command("sh", "-c", editor+` "$1"`, "sh", tmp.Name())
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("editor: %w", err)
	}
	data, err := os.ReadFile(tmp.Name())
	if err != nil {
		return nil, err
	}
	return patch.Lines(string(data)), nil
}

// applyAccepted writes accepted hunks. This is the only place the CLI writes
// source files, and only after the user said yes.
func applyAccepted(c *rpc.Client, p rpc.Patch, accepted [][]bool) error {
	r := root()
	var failed []string
	type write struct {
		path string
		out  []byte
		mode os.FileMode
	}
	var writes []write
	var applied rpc.AppliedParams
	for fi, f := range p.Files {
		touched := false
		for _, a := range accepted[fi] {
			touched = touched || a
		}
		if !touched {
			continue
		}
		// The patch came over RPC; keep its paths inside the repo.
		if rel := duckctx.Rel(r, f.Path); rel == "" {
			failed = append(failed, fmt.Sprintf("%s: outside the repo", f.Path))
			continue
		} else {
			f.Path = rel
		}
		path := filepath.Join(r, f.Path)
		current, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			current = nil
		} else if err != nil {
			return err
		}
		out, err := patch.Apply(current, f, accepted[fi])
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", f.Path, err))
			continue
		}
		mode := os.FileMode(0o644)
		if info, err := os.Stat(path); err == nil {
			mode = info.Mode()
		}
		writes = append(writes, write{path, out, mode})
		applied.Files = append(applied.Files, rpc.AppliedFile{Path: path, Content: string(out)})
	}
	if len(writes) > 0 {
		// Tell the daemon first, so it doesn't review its own patch as an edit.
		c.Call("patch.applied", applied, nil, nil)
	}
	for _, w := range writes {
		if err := os.MkdirAll(filepath.Dir(w.path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(w.path, w.out, w.mode); err != nil {
			return err
		}
		fmt.Println(green("applied ") + relPath(w.path))
	}
	if len(writes) == 0 && len(failed) == 0 {
		fmt.Println("Nothing applied.")
	}
	if len(failed) > 0 {
		return errors.New("refused:\n  " + strings.Join(failed, "\n  "))
	}
	return nil
}
