// Package watch runs commands in a pty for duck watch and watches the repo's
// files for saves made outside Neovim.
package watch

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"github.com/creack/pty"
	"golang.org/x/term"
)

// Run starts args in a pty attached to the terminal, copies its output to
// stdout and to onOutput, and returns the exit code. The user started this
// command; the duck only watches its output.
func Run(args []string, onOutput func([]byte)) (int, error) {
	cmd := exec.Command(args[0], args[1:]...)
	ptmx, err := pty.Start(cmd)
	if err != nil {
		return -1, err
	}
	defer ptmx.Close()

	stdin := int(os.Stdin.Fd())
	if term.IsTerminal(stdin) {
		winch := make(chan os.Signal, 1)
		signal.Notify(winch, syscall.SIGWINCH)
		go func() {
			for range winch {
				pty.InheritSize(os.Stdin, ptmx)
			}
		}()
		winch <- syscall.SIGWINCH
		defer signal.Stop(winch)
		if old, err := term.MakeRaw(stdin); err == nil {
			defer term.Restore(stdin, old)
		}
		go io.Copy(ptmx, os.Stdin)
	}

	buf := make([]byte, 32<<10)
	for {
		n, err := ptmx.Read(buf)
		if n > 0 {
			os.Stdout.Write(buf[:n])
			onOutput(append([]byte(nil), buf[:n]...))
		}
		if err != nil {
			break // EIO when the child exits
		}
	}
	err = cmd.Wait()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal()), nil
		}
		return exit.ExitCode(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}
