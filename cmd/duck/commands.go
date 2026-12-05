package main

import (
	"context"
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
	err = c.Call("ask", rpc.AskParams{Question: q, Files: absAll(files), About: *about}, nil, printDelta)
	fmt.Println()
	return err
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
	fmt.Printf("default: %s\n\n", cfg.Default)
	defaultOK := true
	for _, name := range cfg.ProviderNames() {
		p := cfg.Providers[name]
		fmt.Printf("%s %s\n", bold(name), dim(p.BaseURL))
		client, err := llm.NewClient(name, p)
		if err != nil {
			fmt.Printf("  %s %v\n", red("✗"), err)
			defaultOK = defaultOK && name != cfg.Default
			continue
		}
		for _, t := range []struct {
			label string
			tier  llm.Tier
			model string
		}{{"triage", llm.Triage, p.TriageModel}, {"review", llm.Review, p.ReviewModel}} {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			took, err := client.Ping(ctx, t.tier)
			cancel()
			if err != nil {
				fmt.Printf("  %s %s %s: %v\n", red("✗"), t.label, t.model, err)
				defaultOK = defaultOK && name != cfg.Default
			} else {
				fmt.Printf("  %s %s %s (%s)\n", green("✓"), t.label, t.model, took.Round(time.Millisecond))
			}
		}
	}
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
