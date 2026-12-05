package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/atasoya/duckcode/internal/plan"
	"github.com/atasoya/duckcode/internal/rpc"
)

func cmdPlan(args []string) error {
	if len(args) == 0 {
		path, text := plan.Active(root())
		if path == "" {
			fmt.Println(`No active plan. Start one with: duck plan "<goal>"`)
			return nil
		}
		fmt.Println(dim(relPath(path)))
		fmt.Print(text)
		return nil
	}
	switch args[0] {
	case "list":
		for _, p := range plan.List(root()) {
			fmt.Printf("%-8s %s  %s\n", p.Status, p.Title, dim(relPath(p.Path)))
		}
		return nil
	case "tick":
		if len(args) != 2 {
			return errors.New("usage: duck plan tick <N>")
		}
		n, err := strconv.Atoi(args[1])
		if err != nil {
			return err
		}
		return editActive(func(text string) (string, error) { return plan.Tick(text, n) })
	case "owner":
		if len(args) != 3 {
			return errors.New("usage: duck plan owner <N> <you|pair|duck>")
		}
		n, err := strconv.Atoi(args[1])
		if err != nil {
			return err
		}
		return editActive(func(text string) (string, error) { return plan.SetOwner(text, n, args[2]) })
	case "revise":
		path, text := plan.Active(root())
		if path == "" {
			return errors.New("no active plan")
		}
		c, err := dial()
		if err != nil {
			return err
		}
		defer c.Close()
		text, err = discuss(c, text, strings.Join(args[1:], " "))
		if err != nil {
			return err
		}
		return finish(c, path, text)
	}
	return newPlan(args)
}

func relPath(p string) string {
	if rel, err := filepath.Rel(root(), p); err == nil {
		return rel
	}
	return p
}

func editActive(edit func(string) (string, error)) error {
	path, text := plan.Active(root())
	if path == "" {
		return errors.New("no active plan")
	}
	out, err := edit(text)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(out), 0o644); err != nil {
		return err
	}
	fmt.Println(green("updated ") + relPath(path))
	return nil
}

func newPlan(args []string) error {
	fs := flag.NewFlagSet("plan", flag.ExitOnError)
	var files stringList
	fs.Var(&files, "file", "file the planner should read (repeatable)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	goal := strings.Join(pos, " ")
	c, err := dial()
	if err != nil {
		return err
	}
	defer c.Close()

	fmt.Println(dim("🦆 thinking about what to ask…"))
	var qs rpc.PlanQuestionsResult
	if err := c.Call("plan.questions", rpc.PlanQuestionsParams{Goal: goal, Files: absAll(files)}, &qs, nil); err != nil {
		return err
	}
	var answers []rpc.QA
	for i, q := range qs.Questions {
		fmt.Printf("\n%s %s\n", bold(fmt.Sprintf("%d.", i+1)), q)
		answers = append(answers, rpc.QA{Q: q, A: prompt("> ")})
	}
	fmt.Println(dim("\n🦆 drafting the plan…\n"))
	var res rpc.PlanResult
	if err := c.Call("plan.draft", rpc.PlanDraftParams{Goal: goal, Answers: answers, Files: absAll(files)}, &res, printDelta); err != nil {
		return err
	}
	text, err := discuss(c, res.Plan, "")
	if err != nil {
		return err
	}
	return finish(c, res.Path, text)
}

// discuss runs the push-back loop until the user saves or quits.
func discuss(c *rpc.Client, text, feedback string) (string, error) {
	for {
		if feedback == "" {
			fmt.Println()
			feedback = prompt("Push back or ask for changes, [s]ave, or [q]uit: ")
		}
		switch strings.ToLower(feedback) {
		case "s", "save":
			return text, nil
		case "q", "quit":
			return "", errors.New("plan not saved")
		case "":
			continue
		}
		fmt.Println()
		var res rpc.PlanResult
		if err := c.Call("plan.revise", rpc.PlanReviseParams{Text: text, Feedback: feedback}, &res, printDelta); err != nil {
			return "", err
		}
		if res.Plan != text {
			fmt.Println()
			fmt.Print(res.Plan)
			text = res.Plan
		}
		feedback = ""
	}
}

// finish saves the plan. There is one active plan per repo, so an older
// active plan is marked done first.
func finish(c *rpc.Client, path, text string) error {
	if oldPath, oldText := plan.Active(root()); oldPath != "" && oldPath != path {
		if !confirm(fmt.Sprintf("%s is the active plan. Mark it done and make this one active?", relPath(oldPath))) {
			return errors.New("plan not saved")
		}
		if err := os.WriteFile(oldPath, []byte(plan.Deactivate(oldText)), 0o644); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		return err
	}
	fmt.Printf("%s %s — it's yours; edit it any time.\n", green("Saved"), relPath(path))
	return nil
}
