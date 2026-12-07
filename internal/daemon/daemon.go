// Package daemon is the per-repo process that holds all of duckcode's logic
// and context. Clients (the CLI and the Neovim plugin) talk to it over
// .duck/duck.sock.
//
// One pipeline goroutine owns the context store, the inbox and the trigger
// state. Everything that touches them runs as a closure on that goroutine, so
// updates never race. Model calls run on their own goroutines from a snapshot.
package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	duckctx "github.com/atasoya/duckcode/internal/context"
	"github.com/atasoya/duckcode/internal/history"
	"github.com/atasoya/duckcode/internal/llm"
	"github.com/atasoya/duckcode/internal/rpc"
	"github.com/atasoya/duckcode/internal/trigger"
	"github.com/atasoya/duckcode/internal/watch"
)

const idleTimeout = 15 * time.Minute

type Daemon struct {
	root string
	ln   net.Listener
	ops  chan func()
	quit chan struct{}
	stop sync.Once

	// Owned by the pipeline goroutine.
	store        *duckctx.Store
	gate         *trigger.Gate
	errs         *trigger.Errors
	inbox        []rpc.Item
	nextItem     int
	volume       string
	subs         map[*conn]int64
	patches      map[int]rpc.Patch
	history      *history.Store
	nextPatch    int
	failedBefore map[string]bool
	inflight     map[string]*inflight // triage calls by trigger key
	quietTimer   *time.Timer
	head         string
	conns        int
	idleTimer    *time.Timer
}

type inflight struct{ cancel context.CancelFunc }

type conn struct {
	net.Conn
	mu  sync.Mutex
	enc *json.Encoder
}

func (c *conn) send(m rpc.Message) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.enc.Encode(m)
}

// Run serves the daemon for root until it has been idle for idleTimeout.
func Run(root string) error {
	duckDir := filepath.Join(root, ".duck")
	if err := os.MkdirAll(filepath.Join(duckDir, "state"), 0o755); err != nil {
		return err
	}
	// The daemon outlives whichever client started it, so it logs to a file
	// and must survive writes to that client's closed pipes.
	signal.Ignore(syscall.SIGPIPE)
	if f, err := os.OpenFile(filepath.Join(duckDir, "daemon.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
		log.SetOutput(f)
		defer f.Close()
	}
	ignore := filepath.Join(duckDir, ".gitignore")
	if _, err := os.Stat(ignore); os.IsNotExist(err) {
		os.WriteFile(ignore, []byte("duck.sock\ndaemon.log\nstate/\n"), 0o644)
	}
	if c, err := net.Dial("unix", rpc.DialPath(root)); err == nil {
		c.Close()
		return errors.New("a duck daemon is already running for this repo")
	}
	sock, listen := rpc.SocketPath(root), rpc.ListenPath(root)
	os.Remove(sock)
	os.Remove(listen)
	if listen != sock {
		if err := os.MkdirAll(filepath.Dir(listen), 0o700); err != nil {
			return err
		}
	}
	ln, err := net.Listen("unix", listen)
	if err != nil {
		return err
	}
	defer os.Remove(listen)
	if listen != sock {
		if err := os.Symlink(listen, sock); err != nil {
			return err
		}
		defer os.Remove(sock)
	}

	cfg, err := llm.LoadConfig()
	if err != nil {
		log.Printf("config: %v", err)
		cfg = &llm.Config{Volume: "normal"}
	}
	d := &Daemon{
		root:         root,
		ln:           ln,
		ops:          make(chan func(), 256),
		quit:         make(chan struct{}),
		store:        duckctx.NewStore(root),
		gate:         trigger.NewGate(),
		errs:         trigger.NewErrors(),
		volume:       cfg.Volume,
		subs:         map[*conn]int64{},
		patches:      map[int]rpc.Patch{},
		history:      history.Open(root),
		failedBefore: map[string]bool{},
		inflight:     map[string]*inflight{},
		head:         duckctx.HeadCommit(root),
	}
	d.loadInbox()

	stopWatch, err := watch.Files(root,
		func(rel string) { d.do(func() { d.onSave(rel) }) },
		func() { d.do(d.onGit) })
	if err != nil {
		log.Printf("file watching disabled: %v", err)
	} else {
		defer stopWatch()
	}

	go d.pipeline()
	d.do(d.armIdle)
	log.Printf("duck daemon serving %s", root)

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigs
		d.shutdown()
	}()
	go func() {
		<-d.quit
		ln.Close()
	}()
	for {
		nc, err := ln.Accept()
		if err != nil {
			select {
			case <-d.quit:
				log.Printf("exiting")
				return nil
			default:
				return err
			}
		}
		go d.serve(&conn{Conn: nc, enc: json.NewEncoder(nc)})
	}
}

func (d *Daemon) shutdown() { d.stop.Do(func() { close(d.quit) }) }

func (d *Daemon) pipeline() {
	for op := range d.ops {
		op()
	}
}

// do runs f on the pipeline goroutine.
func (d *Daemon) do(f func()) { d.ops <- f }

// query runs f on the pipeline goroutine and waits for it.
func (d *Daemon) query(f func()) {
	done := make(chan struct{})
	d.ops <- func() { f(); close(done) }
	<-done
}

func (d *Daemon) armIdle() {
	if d.idleTimer != nil {
		d.idleTimer.Stop()
		d.idleTimer = nil
	}
	if d.conns == 0 {
		d.idleTimer = time.AfterFunc(idleTimeout, func() {
			d.do(func() {
				if d.conns == 0 {
					d.shutdown()
				}
			})
		})
	}
}

func (d *Daemon) serve(c *conn) {
	d.do(func() { d.conns++; d.armIdle() })
	defer func() {
		c.Close()
		d.do(func() {
			d.conns--
			delete(d.subs, c)
			d.armIdle()
		})
	}()
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var req rpc.Request
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			continue
		}
		if req.ID == 0 {
			d.notify(req)
			continue
		}
		go d.handle(c, req)
	}
}

// reply is how a handler talks back to one request.
type reply struct {
	c  *conn
	id int64
}

func (r reply) delta(s string) { r.c.send(rpc.Message{ID: r.id, Delta: s}) }

func (r reply) done(result any, err error) {
	m := rpc.Message{ID: r.id, Done: true}
	if err != nil {
		m.Error = err.Error()
	} else if result != nil {
		m.Result, _ = json.Marshal(result)
	}
	r.c.send(m)
}

func (r reply) event(name string, result any) {
	raw, _ := json.Marshal(result)
	r.c.send(rpc.Message{ID: r.id, Event: name, Result: raw})
}

func decode[T any](raw json.RawMessage) (T, error) {
	var v T
	if len(raw) == 0 {
		return v, nil
	}
	err := json.Unmarshal(raw, &v)
	if err != nil {
		err = fmt.Errorf("bad params: %w", err)
	}
	return v, err
}

// client builds a model client from the current config, so config edits take
// effect without restarting the daemon.
func (d *Daemon) client() (*llm.Client, *llm.Config, error) {
	cfg, err := llm.LoadConfig()
	if err != nil {
		return nil, nil, err
	}
	p, ok := cfg.Providers[cfg.Default]
	if !ok {
		return nil, cfg, errors.New("no provider configured; set one in " + llm.ConfigPath() + " and run duck doctor")
	}
	c, err := llm.NewClient(cfg.Default, p)
	if err != nil {
		return nil, cfg, fmt.Errorf("%w (run duck doctor)", err)
	}
	return c, cfg, nil
}
