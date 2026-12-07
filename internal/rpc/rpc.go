// Package rpc defines the JSON-lines protocol spoken on .duck/duck.sock.
//
// A client sends one Request per line. Requests with ID 0 are notifications
// (editor events, watch output) and get no reply. Every other request gets one
// or more Messages with the same ID: zero or more deltas or events, then
// exactly one message with Done set.
package rpc

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

type Request struct {
	ID     int64           `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

type Message struct {
	ID     int64           `json:"id"`
	Delta  string          `json:"delta,omitempty"`
	Event  string          `json:"event,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
	Done   bool            `json:"done,omitempty"`
}

// Severity of a duck comment, ordered from least to most urgent.
type Severity string

const (
	Consider  Severity = "consider"
	ShouldFix Severity = "should_fix"
	Blocker   Severity = "blocker"
)

func (s Severity) Rank() int {
	switch s {
	case Blocker:
		return 3
	case ShouldFix:
		return 2
	case Consider:
		return 1
	}
	return 0
}

// Item is one entry in the inbox.
type Item struct {
	ID        int       `json:"id"`
	Kind      string    `json:"kind"` // comment, question, progress, hole
	Severity  Severity  `json:"severity"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	File      string    `json:"file,omitempty"`
	Line      int       `json:"line,omitempty"`
	Step      int       `json:"step,omitempty"`
	Key       string    `json:"key,omitempty"` // trigger key, used for cooldowns and dismiss feedback
	Interrupt bool      `json:"interrupt,omitempty"`
	Created   time.Time `json:"created"`
}

// Selection is a range of a file the user is pointing at.
type Selection struct {
	File  string `json:"file"`
	Start int    `json:"start"`
	End   int    `json:"end"`
	Text  string `json:"text"`
}

// Hunk replaces OldLines starting at Start (1-based) with NewLines.
// A new file has Start 1 and no OldLines.
type Hunk struct {
	Start    int      `json:"start"`
	OldLines []string `json:"old_lines"`
	NewLines []string `json:"new_lines"`
}

type FilePatch struct {
	Path     string `json:"path"`
	BaseHash string `json:"base_hash"` // sha256 hex of the file the patch was based on; "" means the file must not exist
	Hunks    []Hunk `json:"hunks"`
}

type Patch struct {
	ID           int         `json:"id"`
	Reason       string      `json:"reason"`
	Files        []FilePatch `json:"files"`
	Conversation int         `json:"conversation,omitempty"` // history entry recording it
}

// Turn is one exchange in a conversation.
type Turn struct {
	Kind     string    `json:"kind"` // ask, review, write, outcome, plan
	Question string    `json:"question,omitempty"`
	Answer   string    `json:"answer,omitempty"`
	Time     time.Time `json:"time"`
}

// Conversation is one history entry: an ask thread, a write request or a
// plan session.
type Conversation struct {
	ID      int       `json:"id"`
	Kind    string    `json:"kind"` // ask, write, plan
	Title   string    `json:"title"`
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
	Turns   []Turn    `json:"turns"`
}

type ConversationInfo struct {
	ID      int       `json:"id"`
	Kind    string    `json:"kind"`
	Title   string    `json:"title"`
	Turns   int       `json:"turns"`
	Updated time.Time `json:"updated"`
}

type Hole struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

// Params for the methods clients call.
type (
	AskParams struct {
		Question  string     `json:"question"`
		Selection *Selection `json:"selection,omitempty"`
		Files     []string   `json:"files,omitempty"`
		About     int        `json:"about,omitempty"` // inbox item id
		// Conversation continues a history entry; 0 starts a new one.
		Conversation int `json:"conversation,omitempty"`
	}
	// RunParams is a shell command the user typed; it runs in the repo root.
	RunParams struct {
		Command string `json:"command"`
	}
	ReviewParams struct {
		Conversation int `json:"conversation,omitempty"`
	}
	HistoryParams struct {
		ID int `json:"id"`
	}
	WriteParams struct {
		Target    string     `json:"target"`
		Selection *Selection `json:"selection,omitempty"`
		Files     []string   `json:"files,omitempty"`
		About     int        `json:"about,omitempty"`
	}
	PlanQuestionsParams struct {
		Goal  string   `json:"goal"`
		Files []string `json:"files,omitempty"`
	}
	QA struct {
		Q string `json:"q"`
		A string `json:"a"`
	}
	PlanDraftParams struct {
		Goal         string   `json:"goal"`
		Answers      []QA     `json:"answers"`
		Files        []string `json:"files,omitempty"`
		Conversation int      `json:"conversation,omitempty"`
	}
	PlanReviseParams struct {
		Text         string `json:"text"`
		Feedback     string `json:"feedback"`
		Conversation int    `json:"conversation,omitempty"`
	}
	RejectParams struct {
		ID     int    `json:"id"`
		Reason string `json:"reason"`
	}
	// AppliedParams carries the content files will have once a patch is
	// applied, so the save that follows is not mistaken for the user's edit.
	AppliedFile struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	AppliedParams struct {
		ID    int           `json:"id,omitempty"` // patch id, to record the outcome
		Files []AppliedFile `json:"files"`
	}
	DismissParams struct {
		ID     int    `json:"id"`
		Reason string `json:"reason,omitempty"`
	}
	VolumeParams struct {
		Level string `json:"level"`
	}
	SaveEvent struct {
		Path string `json:"path"`
	}
	CursorEvent struct {
		Path     string `json:"path"`
		Line     int    `json:"line"`
		Function string `json:"function,omitempty"`
	}
	Diagnostic struct {
		Line     int    `json:"line"`
		Severity string `json:"severity"`
		Message  string `json:"message"`
		Source   string `json:"source,omitempty"`
	}
	DiagnosticsEvent struct {
		Path  string       `json:"path"`
		Items []Diagnostic `json:"items"`
	}
	OpenEvent struct {
		Paths []string `json:"paths"`
	}
	CommandEvent struct {
		Cmd  string `json:"cmd"`
		Data string `json:"data,omitempty"`
		Code int    `json:"code"`
	}
)

// Results.
type (
	RunResult struct {
		Code int `json:"code"`
	}
	AskResult struct {
		Answer       string `json:"answer"`
		Conversation int    `json:"conversation"`
	}
	PlanQuestionsResult struct {
		Questions    []string `json:"questions"`
		Conversation int      `json:"conversation,omitempty"`
	}
	PlanResult struct {
		Reply        string `json:"reply,omitempty"`
		Plan         string `json:"plan"`
		Path         string `json:"path,omitempty"`
		Conversation int    `json:"conversation,omitempty"`
	}
	PlanInfo struct {
		Path   string `json:"path"`
		Title  string `json:"title"`
		Status string `json:"status"`
	}
	InitResult struct {
		Content string `json:"content"`
	}
	InboxResult struct {
		Items  []Item `json:"items"`
		Volume string `json:"volume"`
	}
	StatusResult struct {
		Root     string `json:"root"`
		Provider string `json:"provider"`
		Volume   string `json:"volume"`
		Inbox    int    `json:"inbox"`
		Plan     string `json:"plan,omitempty"`
	}
)

// SocketPath returns the daemon socket name for a repo root. When that path
// is too long for a unix socket, it is a symlink to the real socket.
func SocketPath(root string) string { return filepath.Join(root, ".duck", "duck.sock") }

// maxSocketPath stays under the sun_path limit (104 bytes on macOS).
const maxSocketPath = 100

// ListenPath is where the daemon binds: SocketPath itself, or a short path
// under /tmp that SocketPath links to.
func ListenPath(root string) string {
	if p := SocketPath(root); len(p) < maxSocketPath {
		return p
	}
	sum := sha256.Sum256([]byte(root))
	return filepath.Join("/tmp", fmt.Sprintf("duck-%d", os.Getuid()), hex.EncodeToString(sum[:8])+".sock")
}

// DialPath resolves SocketPath to the socket clients connect to.
func DialPath(root string) string {
	p := SocketPath(root)
	if target, err := os.Readlink(p); err == nil {
		return target
	}
	return p
}

// Client is a connection to the daemon. It is safe for concurrent use.
type Client struct {
	conn net.Conn
	enc  *json.Encoder
	mu   sync.Mutex
	next int64
	subs map[int64]chan Message
	err  error
}

// Dial connects to the daemon for root, starting it if the socket is missing
// or dead.
func Dial(root string) (*Client, error) {
	conn, err := net.Dial("unix", DialPath(root))
	if err != nil {
		if err := startDaemon(root); err != nil {
			return nil, err
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			conn, err = net.Dial("unix", DialPath(root))
			if err == nil || time.Now().After(deadline) {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if err != nil {
			return nil, errors.New("duck daemon did not start; see .duck/daemon.log")
		}
	}
	c := &Client{conn: conn, enc: json.NewEncoder(conn), subs: map[int64]chan Message{}}
	go c.readLoop()
	return c, nil
}

func startDaemon(root string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(root, ".duck"), 0o755); err != nil {
		return err
	}
	logf, err := os.OpenFile(filepath.Join(root, ".duck", "daemon.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer logf.Close()
	cmd := exec.Command(exe, "daemon")
	cmd.Dir = root
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func (c *Client) readLoop() {
	sc := bufio.NewScanner(c.conn)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var m Message
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		c.mu.Lock()
		ch := c.subs[m.ID]
		if m.Done {
			delete(c.subs, m.ID)
		}
		c.mu.Unlock()
		if ch != nil {
			ch <- m
			if m.Done {
				close(ch)
			}
		}
	}
	c.mu.Lock()
	c.err = sc.Err()
	if c.err == nil {
		c.err = io.EOF
	}
	for id, ch := range c.subs {
		ch <- Message{ID: id, Error: "connection to duck daemon lost", Done: true}
		close(ch)
		delete(c.subs, id)
	}
	c.mu.Unlock()
}

// Stream sends a request and returns the channel of its replies. The channel
// is closed after the Done message.
func (c *Client) Stream(method string, params any) (<-chan Message, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	ch := make(chan Message, 64)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return nil, c.err
	}
	c.next++
	id := c.next
	c.subs[id] = ch
	if err := c.enc.Encode(Request{ID: id, Method: method, Params: raw}); err != nil {
		delete(c.subs, id)
		return nil, err
	}
	return ch, nil
}

// Call sends a request, waits for Done and decodes its result into out.
// Deltas are passed to onDelta when it is not nil.
func (c *Client) Call(method string, params, out any, onDelta func(string)) error {
	ch, err := c.Stream(method, params)
	if err != nil {
		return err
	}
	for m := range ch {
		if m.Delta != "" && onDelta != nil {
			onDelta(m.Delta)
		}
		if m.Done {
			if m.Error != "" {
				return errors.New(m.Error)
			}
			if out != nil && len(m.Result) > 0 {
				return json.Unmarshal(m.Result, out)
			}
			return nil
		}
	}
	return io.EOF
}

// Notify sends a notification that gets no reply.
func (c *Client) Notify(method string, params any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.enc.Encode(Request{Method: method, Params: raw})
}

func (c *Client) Close() error { return c.conn.Close() }
