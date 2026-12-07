// Command duck is a pair programmer that acts like a senior engineer sitting
// next to you. The same binary is the CLI and the per-repo daemon.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"strings"

	duckctx "github.com/atasoya/duckcode/internal/context"
	"github.com/atasoya/duckcode/internal/daemon"
	"github.com/atasoya/duckcode/internal/rpc"
	"github.com/atasoya/duckcode/internal/tui"
	"golang.org/x/term"
)

// banner is printed after a successful `duck init`. Not a prompt, so a Go
// constant is fine here.
const banner = `
        ,~~.
       (  - )>
   ) ~~'   (
  (  .__)   )
    -.____,'
  duck init complete — DUCK.md written
`

const usage = `duck — a pair programmer that acts like a senior engineer

Usage:
  duck                        open the TUI (in a terminal)
  duck tui                    open the TUI: inbox, ask, plans, write, holes,
                              config and the daemon, in one screen
  duck ask "<question>" [--file F]... [--about N] [--continue | --conversation N]
                              answer using recent diffs, errors and the plan;
                              --continue follows up on the latest conversation
  duck watch -- <cmd>...      run a command, comment when it matters
  duck review                 review the uncommitted diff against the plan
  duck plan "<goal>" [--file F]...
                              plan a feature with the duck
  duck plan                   show the active plan
  duck plan list              list plans
  duck plan tick <N>          tick step N
  duck plan owner <N> <you|pair|duck>
  duck plan revise "<feedback>"
                              push back on the active plan
  duck write "<target>" [--file F]... [--about N]
                              propose a patch or scaffold ("step 2", "next",
                              or a description); applies only what you accept
  duck init                   write DUCK.md with the repo's conventions
  duck remove                 removes everything related to duck from the directory
  duck doctor                 check configured providers

  duck history                list past conversations (asks, writes, plans)
  duck history <N>            show one conversation
  duck history delete <N>     delete one

  duck inbox [dismiss <N> [reason]]
  duck holes                  list 🦆 YOUR TURN markers
  duck volume quiet|normal|chatty
  duck status
  duck daemon                 run the daemon in the foreground
`

func main() {
	if len(os.Args) < 2 {
		if term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())) {
			runTUI()
			return
		}
		fmt.Print(usage)
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "ask":
		err = cmdAsk(args)
	case "watch":
		err = cmdWatch(args)
	case "review":
		err = cmdReview()
	case "plan":
		err = cmdPlan(args)
	case "write":
		err = cmdWrite(args)
	case "init":
		err = cmdInit()
	case "remove":
		err = cmdRemove()
	case "doctor":
		err = cmdDoctor()
	case "history":
		err = cmdHistory(args)
	case "inbox":
		err = cmdInbox(args)
	case "holes":
		err = cmdHoles()
	case "volume":
		err = cmdVolume(args)
	case "status":
		err = cmdStatus()
	case "tui":
		runTUI()
		return
	case "daemon":
		err = daemon.Run(root())
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "duck: unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		var exit exitCode
		if asExit(err, &exit) {
			os.Exit(int(exit))
		}
		fmt.Fprintln(os.Stderr, red("duck: ")+err.Error())
		os.Exit(1)
	}
	if cmd == "init" {
		fmt.Print(green(banner))
	}
}

func runTUI() {
	note, err := tui.Run(root())
	if err != nil {
		fmt.Fprintln(os.Stderr, red("duck: ")+err.Error())
		os.Exit(1)
	}
	if note != "" {
		fmt.Println(note)
	}
}

// exitCode passes a child's exit status through duck watch.
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit %d", int(e)) }

func asExit(err error, e *exitCode) bool {
	x, ok := err.(exitCode)
	*e = x
	return ok
}

func root() string {
	wd, _ := os.Getwd()
	return duckctx.Root(wd)
}

func dial() (*rpc.Client, error) { return rpc.Dial(root()) }

type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

// parse lets flags appear before or after positional arguments.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

var stdin = bufio.NewReader(os.Stdin)

func prompt(q string) string {
	fmt.Print(q)
	line, _ := stdin.ReadString('\n')
	return strings.TrimSpace(line)
}

func confirm(q string) bool {
	a := strings.ToLower(prompt(q + " [y/N] "))
	return a == "y" || a == "yes"
}

var color = term.IsTerminal(int(os.Stdout.Fd()))

func paint(code, s string) string {
	if !color {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func red(s string) string    { return paint("31", s) }
func green(s string) string  { return paint("32", s) }
func yellow(s string) string { return paint("33", s) }
func dim(s string) string    { return paint("2", s) }
func bold(s string) string   { return paint("1", s) }

func severityLabel(s rpc.Severity) string {
	switch s {
	case rpc.Blocker:
		return red("blocker")
	case rpc.ShouldFix:
		return yellow("should fix")
	}
	return dim("consider")
}
