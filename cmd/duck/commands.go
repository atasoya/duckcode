package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/atasoya/duckcode/internal/llm"
	"github.com/atasoya/duckcode/internal/rpc"
	"github.com/atasoya/duckcode/internal/watch"
)

func printDelta(s string) { fmt.Print(s) }

func cmdAsk(args []string) error {
	fs := flag.NewFlagSet("ask", flag.ExitOnError)
	var files stringList
	fs.Var(&files, "file", "include this file (repeatable)")
	about := fs.Int("about", 0, "ask about inbox item N")
	cont := fs.Bool("continue", false, "continue the latest ask conversation")
	convID := fs.Int("conversation", 0, "continue conversation N (see duck history)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	q := strings.Join(pos, " ")
	if q == "" && *about == 0 {
		return errors.New(`usage: duck ask "<question>"`)
	}
	c, err := dial()
	if err != nil {
		return err
	}
	defer c.Close()
	conv := *convID
	if *cont && conv == 0 {
		if conv, err = latestAsk(c); err != nil {
			return err
		}
	}
	var res rpc.AskResult
	err = c.Call("ask", rpc.AskParams{Question: q, Files: absAll(files), About: *about, Conversation: conv}, &res, printDelta)
	fmt.Println()
	if err == nil && res.Conversation != 0 {
		fmt.Println(dim(fmt.Sprintf("conversation #%d · duck ask --continue to follow up", res.Conversation)))
	}
	return err
}

// latestAsk is the most recent ask conversation, or 0 when there is none.
func latestAsk(c *rpc.Client) (int, error) {
	var list []rpc.ConversationInfo
	if err := c.Call("history.list", nil, &list, nil); err != nil {
		return 0, err
	}
	for _, it := range list {
		if it.Kind == "ask" {
			return it.ID, nil
		}
	}
	return 0, nil
}

func cmdHistory(args []string) error {
	c, err := dial()
	if err != nil {
		return err
	}
	defer c.Close()
	if len(args) == 0 {
		var list []rpc.ConversationInfo
		if err := c.Call("history.list", nil, &list, nil); err != nil {
			return err
		}
		if len(list) == 0 {
			fmt.Println("No history yet.")
			return nil
		}
		for _, it := range list {
			fmt.Printf("%s %-5s %s  %s\n", bold(fmt.Sprintf("#%-4d", it.ID)), it.Kind, it.Title,
				dim(fmt.Sprintf("%d turn%s · %s", it.Turns, plural(it.Turns), it.Updated.Local().Format("Jan 2 15:04"))))
		}
		fmt.Println(dim("\nduck history N  ·  duck ask --conversation N \"...\"  ·  duck history delete N"))
		return nil
	}
	if args[0] == "delete" {
		if len(args) != 2 {
			return errors.New("usage: duck history delete <N>")
		}
		id, err := strconv.Atoi(strings.TrimPrefix(args[1], "#"))
		if err != nil {
			return err
		}
		return c.Call("history.delete", rpc.HistoryParams{ID: id}, nil, nil)
	}
	id, err := strconv.Atoi(strings.TrimPrefix(args[0], "#"))
	if err != nil {
		return errors.New("usage: duck history [N | delete N]")
	}
	var conv rpc.Conversation
	if err := c.Call("history.get", rpc.HistoryParams{ID: id}, &conv, nil); err != nil {
		return err
	}
	fmt.Printf("%s %s %s\n", bold(fmt.Sprintf("#%d", conv.ID)), conv.Kind, bold(conv.Title))
	for _, t := range conv.Turns {
		fmt.Println(dim("\n" + t.Time.Local().Format("Jan 2 15:04") + " · " + t.Kind))
		if t.Question != "" {
			fmt.Println(yellow("you › ") + t.Question)
		}
		if t.Answer != "" {
			fmt.Println(green("🦆 › ") + t.Answer)
		}
	}
	return nil
}

func absAll(files []string) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i], _ = filepath.Abs(f)
	}
	return out
}

func cmdReview() error {
	c, err := dial()
	if err != nil {
		return err
	}
	defer c.Close()
	err = c.Call("review", nil, nil, printDelta)
	fmt.Println()
	return err
}

func cmdWatch(args []string) error {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		return errors.New("usage: duck watch -- <cmd> [args...]")
	}
	c, err := dial()
	if err != nil {
		return err
	}
	defer c.Close()
	cmdline := strings.Join(args, " ")

	sub, err := c.Stream("subscribe", nil)
	if err != nil {
		return err
	}
	// Comments print between output lines; the terminal is in raw mode while
	// the command runs, hence \r\n.
	var mu sync.Mutex
	running := true
	type triagedEvent struct {
		Key   string `json:"key"`
		Error string `json:"error"`
	}
	triaged := make(chan triagedEvent, 16)
	go func() {
		for m := range sub {
			switch m.Event {
			case "inbox":
				var ev struct {
					New *rpc.Item `json:"new"`
				}
				if json.Unmarshal(m.Result, &ev) == nil && ev.New != nil {
					mu.Lock()
					nl := "\n"
					if running {
						nl = "\r\n"
					}
					fmt.Fprint(os.Stderr, formatItem(*ev.New, nl))
					mu.Unlock()
				}
			case "triaged":
				var ev triagedEvent
				if json.Unmarshal(m.Result, &ev) == nil {
					triaged <- ev
				}
			}
		}
	}()

	c.Notify("event.start", rpc.CommandEvent{Cmd: cmdline})
	code, err := watch.Run(args, func(b []byte) {
		c.Notify("event.output", rpc.CommandEvent{Cmd: cmdline, Data: string(b)})
	})
	if err != nil {
		return err
	}
	mu.Lock()
	running = false
	mu.Unlock()
	c.Notify("event.exit", rpc.CommandEvent{Cmd: cmdline, Code: code})

	if code != 0 {
		// Give the duck a moment to look at the failure; its comment also
		// lands in the inbox, so waiting is a convenience, not a requirement.
		fmt.Fprintln(os.Stderr, dim("🦆 looking at the failure… (ctrl-c to skip)"))
		timeout := time.After(90 * time.Second)
	wait:
		for {
			select {
			case ev := <-triaged:
				if strings.HasPrefix(ev.Key, "exit:"+cmdline+":") {
					if ev.Error != "" {
						fmt.Fprintln(os.Stderr, red("🦆 couldn't look: ")+ev.Error)
					}
					break wait
				}
			case <-timeout:
				break wait
			}
		}
	}
	return exitCode(code)
}

func formatItem(it rpc.Item, nl string) string {
	loc := ""
	if it.File != "" {
		loc = dim(fmt.Sprintf("  %s:%d", it.File, it.Line))
	}
	body := strings.ReplaceAll(strings.TrimSpace(it.Body), "\n", nl+"   ")
	return fmt.Sprintf("%s🦆 #%d %s %s%s%s   %s%s", nl, it.ID, severityLabel(it.Severity), bold(it.Title), loc, nl, body, nl)
}

func cmdInbox(args []string) error {
	c, err := dial()
	if err != nil {
		return err
	}
	defer c.Close()
	if len(args) > 0 && args[0] == "dismiss" {
		if len(args) < 2 {
			return errors.New("usage: duck inbox dismiss <N> [reason]")
		}
		id, err := strconv.Atoi(args[1])
		if err != nil {
			return err
		}
		return c.Call("inbox.dismiss", rpc.DismissParams{ID: id, Reason: strings.Join(args[2:], " ")}, nil, nil)
	}
	var res rpc.InboxResult
	if err := c.Call("inbox.list", nil, &res, nil); err != nil {
		return err
	}
	if len(res.Items) == 0 {
		fmt.Printf("Inbox is empty (volume: %s).\n", res.Volume)
		return nil
	}
	for _, it := range res.Items {
		fmt.Print(formatItem(it, "\n"))
	}
	fmt.Println(dim("\nduck ask --about N  ·  duck write --about N \"fix\"  ·  duck inbox dismiss N [reason]"))
	return nil
}

func cmdHoles() error {
	c, err := dial()
	if err != nil {
		return err
	}
	defer c.Close()
	var holes []rpc.Hole
	if err := c.Call("holes", nil, &holes, nil); err != nil {
		return err
	}
	if len(holes) == 0 {
		fmt.Println("No holes left.")
	}
	for _, h := range holes {
		fmt.Printf("%s:%d: %s\n", h.File, h.Line, h.Text)
	}
	return nil
}

func cmdVolume(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: duck volume quiet|normal|chatty")
	}
	c, err := dial()
	if err != nil {
		return err
	}
	defer c.Close()
	return c.Call("volume", rpc.VolumeParams{Level: args[0]}, nil, nil)
}

func cmdStatus() error {
	c, err := dial()
	if err != nil {
		return err
	}
	defer c.Close()
	var s rpc.StatusResult
	if err := c.Call("status", nil, &s, nil); err != nil {
		return err
	}
	fmt.Printf("repo:     %s\nprovider: %s\nvolume:   %s\ninbox:    %d\nplan:     %s\n", s.Root, s.Provider, s.Volume, s.Inbox, s.Plan)
	return nil
}

func cmdInit() error {
	cfg, err := llm.LoadConfig()
	if err != nil {
		return err
	}
	fmt.Printf("Are you mostly (1) learning, (2) shipping as a working developer, or (3) want everything written for you? [current: %s, %s] ", cfg.Mode, cfg.Voice)
	switch prompt("") {
	case "1":
		err = llm.SaveUserPrefs("learn", "mentor")
	case "2":
		err = llm.SaveUserPrefs("balanced", "peer")
	case "3":
		err = llm.SaveUserPrefs("ship", "peer")
	}
	if err != nil {
		return err
	}
	c, err := dial()
	if err != nil {
		return err
	}
	defer c.Close()
	fmt.Println(dim("Scanning the repo…"))
	var res rpc.InitResult
	if err := c.Call("init", nil, &res, printDelta); err != nil {
		return err
	}
	fmt.Println()
	path := filepath.Join(root(), "DUCK.md")
	q := "Write DUCK.md?"
	if _, err := os.Stat(path); err == nil {
		q = "Overwrite the existing DUCK.md?"
	}
	if !confirm(q) {
		fmt.Println("Not written.")
		return nil
	}
	if err := os.WriteFile(path, []byte(res.Content), 0o644); err != nil {
		return err
	}
	fmt.Println(green("Wrote DUCK.md.") + " Edit it freely; the duck follows it over its own taste.")
	return nil
}

func cmdDoctor() error {
	cfg, err := llm.LoadConfig()
	if err != nil {
		return err
	}
	fmt.Printf("config:  %s\n", llm.ConfigPath())
	if len(cfg.Providers) == 0 {
		fmt.Println(red("No providers configured.") + " Set ANTHROPIC_API_KEY, DEEPSEEK_API_KEY or MIMO_API_KEY, or add [providers.<name>] to the config.")
		return errors.New("no providers")
	}
	fmt.Printf("default: %s\n", cfg.Default)
	last := ""
	defaultOK := cfg.Check(func(ch llm.Check) {
		if ch.Provider != last {
			last = ch.Provider
			fmt.Printf("\n%s %s\n", bold(ch.Provider), dim(cfg.Providers[ch.Provider].BaseURL))
		}
		switch {
		case ch.Label == "":
			fmt.Printf("  %s %v\n", red("✗"), ch.Err)
		case ch.Err != nil:
			fmt.Printf("  %s %s %s: %v\n", red("✗"), ch.Label, ch.Model, ch.Err)
		default:
			fmt.Printf("  %s %s %s (%s)\n", green("✓"), ch.Label, ch.Model, ch.Took.Round(time.Millisecond))
		}
	})
	if !defaultOK {
		return errors.New("the default provider is not working")
	}
	return nil
}

func cmdRemove() error {
	dir := filepath.Join(root(), ".duck")
	if _, err := os.Stat(dir); err != nil {
		fmt.Println("No .duck/ here so nothing to remove!")
		return nil
	}

	fmt.Printf("%s removes all project duck state:\n", red("warning"))
	fmt.Printf("  %s  (socket, daemon.log, state/, plans/, .gitignore)\n", dir)
	fmt.Println(dim("user config ~/.config/duck/config.toml is left alone"))
	if !confirm("Remove .duck/?") {
		fmt.Println("Aborted.")
		return nil
	}

	if c, err := dial(); err == nil {
		_ = c.Call("stop", nil, nil, nil)
		c.Close()
	}

	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	fmt.Println(green("Removed .duck/") + ". Run `duck init` to set this project up again.")
	return nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
