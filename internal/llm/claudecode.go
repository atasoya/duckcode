package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// viaClaudeCode runs replies through the user's installed Claude Code CLI,
// which is signed in with their Claude subscription. duck never reads or sends
// that login itself; the CLI does. Tools are off, so the reply is text only.
const viaClaudeCode = "claude-code"

// cliEvent is the subset of `claude -p --output-format stream-json` we read.
type cliEvent struct {
	Type    string `json:"type"`
	IsError bool   `json:"is_error"`
	Result  string `json:"result"`
	Event   struct {
		Type  string `json:"type"`
		Delta struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"delta"`
	} `json:"event"`
}

// streamCLI sends one message through the CLI and streams the text back.
func (c *Client) streamCLI(ctx context.Context, t Tier, system, user string, onDelta func(string)) (string, error) {
	args := []string{
		"-p",
		"--model", c.model(t),
		"--system-prompt", system,
		"--tools", "",
		"--no-session-persistence",
		"--disable-slash-commands",
		// Skip the user's hooks and settings: they would add their own context.
		"--setting-sources", "",
		"--output-format", "stream-json",
		"--verbose",
		"--include-partial-messages",
	}
	cmd := exec.CommandContext(ctx, "claude", args...)
	cmd.Stdin = strings.NewReader(user)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", fmt.Errorf("%s: %w", c.Name, err)
	}
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("%s: cannot start the claude CLI: %w", c.Name, err)
	}

	var out strings.Builder
	var failure string
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var ev cliEvent
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		switch ev.Type {
		case "stream_event":
			if ev.Event.Type == "content_block_delta" && ev.Event.Delta.Type == "text_delta" {
				out.WriteString(ev.Event.Delta.Text)
				if onDelta != nil {
					onDelta(ev.Event.Delta.Text)
				}
			}
		case "result":
			if ev.IsError {
				failure = ev.Result
			}
		}
	}
	waitErr := cmd.Wait()
	if err := ctx.Err(); err != nil {
		return out.String(), err
	}
	if failure == "" && waitErr != nil {
		failure = strings.TrimSpace(stderr.String())
		if failure == "" {
			failure = waitErr.Error()
		}
	}
	if failure != "" {
		return out.String(), fmt.Errorf("%s: claude CLI: %s", c.Name, short(failure))
	}
	return out.String(), nil
}

// pingCLI is the doctor's check for the CLI route.
func (c *Client) pingCLI(ctx context.Context, t Tier) (time.Duration, error) {
	start := time.Now()
	_, err := c.streamCLI(ctx, t, "Answer briefly.", "Reply with: ok", nil)
	if err != nil {
		return 0, err
	}
	return time.Since(start), nil
}

// errNoCLI explains what to install when the claude binary is missing.
var errNoCLI = errors.New("the claude CLI is not on PATH; install Claude Code and run `claude` once to sign in")
