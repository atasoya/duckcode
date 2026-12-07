package tui

import (
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/atasoya/duckcode/internal/rpc"
)

// session owns the TUI's one connection to the repo's daemon. It dials on
// demand (which starts the daemon, as the CLI does) and keeps an inbox
// subscription open on every connection it makes.
type session struct {
	root string
	prog *tea.Program

	mu      sync.Mutex
	c       *rpc.Client
	removed bool // .duck/ was deleted: never start a daemon again
}

type (
	inboxMsg struct {
		rpc.InboxResult
		New *rpc.Item `json:"new,omitempty"`
	}
	connectedMsg    struct{}
	disconnectedMsg struct{}
	// deltaMsg is streamed model output for the view named by dest.
	deltaMsg struct {
		dest string
		text string
	}
)

func (s *session) client() (*rpc.Client, error) {
	c, fresh, err := s.connect()
	if fresh {
		s.prog.Send(connectedMsg{})
	}
	return c, err
}

func (s *session) connect() (*rpc.Client, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.removed {
		return nil, false, errors.New(".duck/ was removed; restart duck to set it up again")
	}
	if s.c != nil {
		return s.c, false, nil
	}
	c, err := rpc.Dial(s.root)
	if err != nil {
		return nil, false, err
	}
	sub, err := c.Stream("subscribe", nil)
	if err != nil {
		c.Close()
		return nil, false, err
	}
	s.c = c
	go s.listen(c, sub)
	return c, true, nil
}

func (s *session) listen(c *rpc.Client, sub <-chan rpc.Message) {
	for m := range sub {
		if m.Event != "inbox" {
			continue
		}
		var ev inboxMsg
		if json.Unmarshal(m.Result, &ev) == nil {
			s.prog.Send(ev)
		}
	}
	s.mu.Lock()
	lost := s.c == c
	if lost {
		s.c = nil
	}
	s.mu.Unlock()
	c.Close()
	if lost {
		s.prog.Send(disconnectedMsg{})
	}
}

// call runs one request, passing streamed deltas to dest.
func (s *session) call(method string, params, out any, dest string) error {
	c, err := s.client()
	if err != nil {
		return err
	}
	var onDelta func(string)
	if dest != "" {
		b := &deltaBatch{send: func(text string) { s.prog.Send(deltaMsg{dest, text}) }}
		defer b.close()
		onDelta = b.add
	}
	return c.Call(method, params, out, onDelta)
}

// deltaEvery is how often streamed text reaches the UI. One message per token
// makes every key press wait behind a re-wrap of the whole transcript.
const deltaEvery = 50 * time.Millisecond

// deltaBatch joins streamed text into one message per deltaEvery.
type deltaBatch struct {
	mu    sync.Mutex
	buf   strings.Builder
	timer *time.Timer
	send  func(string)
}

func (b *deltaBatch) add(text string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.WriteString(text)
	if b.timer == nil {
		b.timer = time.AfterFunc(deltaEvery, b.flush)
	}
}

func (b *deltaBatch) flush() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.timer = nil
	b.sendLocked()
}

// close sends what is left. It holds the lock while sending so a late flush
// cannot overtake it.
func (b *deltaBatch) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	b.sendLocked()
}

func (b *deltaBatch) sendLocked() {
	if text := b.buf.String(); text != "" {
		b.buf.Reset()
		b.send(text)
	}
}

// stop shuts the daemon down and waits until its socket stops answering, so
// a following dial starts a fresh one.
func (s *session) stop() error {
	s.mu.Lock()
	c := s.c
	s.c = nil
	s.mu.Unlock()
	if c == nil {
		var err error
		if c, err = s.dialExisting(); err != nil {
			return nil // nothing running
		}
	}
	err := c.Call("stop", nil, nil, nil)
	c.Close()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		conn, derr := net.Dial("unix", rpc.DialPath(s.root))
		if derr != nil {
			return err
		}
		conn.Close()
	}
	return errors.New("the daemon did not stop")
}

// dialExisting connects only if a daemon is already running.
func (s *session) dialExisting() (*rpc.Client, error) {
	conn, err := net.Dial("unix", rpc.DialPath(s.root))
	if err != nil {
		return nil, err
	}
	conn.Close()
	return rpc.Dial(s.root)
}

func (s *session) markRemoved() {
	s.mu.Lock()
	s.removed = true
	s.mu.Unlock()
}
