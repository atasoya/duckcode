// Package history keeps the repo's conversations with the duck: ask threads,
// write requests and plan sessions. Each conversation is one JSON file in
// .duck/state/history/, so appending a turn rewrites one small file.
package history

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/atasoya/duckcode/internal/rpc"
)

// Store is safe for concurrent use; the daemon is its only writer.
type Store struct {
	dir  string
	mu   sync.Mutex
	next int
}

func Dir(root string) string { return filepath.Join(root, ".duck", "state", "history") }

func Open(root string) *Store {
	s := &Store{dir: Dir(root)}
	for _, id := range s.ids() {
		s.next = max(s.next, id)
	}
	return s
}

func (s *Store) ids() []int {
	entries, _ := os.ReadDir(s.dir)
	var ids []int
	for _, e := range entries {
		if id, err := strconv.Atoi(strings.TrimSuffix(e.Name(), ".json")); err == nil && strings.HasSuffix(e.Name(), ".json") {
			ids = append(ids, id)
		}
	}
	return ids
}

func (s *Store) path(id int) string { return filepath.Join(s.dir, fmt.Sprintf("%d.json", id)) }

// Title shortens a first message to a one-line title.
func Title(text string) string {
	t := strings.Join(strings.Fields(text), " ")
	if r := []rune(t); len(r) > 72 {
		t = string(r[:71]) + "…"
	}
	if t == "" {
		t = "(untitled)"
	}
	return t
}

// Start creates a conversation holding its first turn.
func (s *Store) Start(kind, title string, first rpc.Turn) (rpc.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next++
	now := time.Now()
	if first.Time.IsZero() {
		first.Time = now
	}
	c := rpc.Conversation{ID: s.next, Kind: kind, Title: Title(title), Created: now, Updated: now, Turns: []rpc.Turn{first}}
	return c, s.write(c)
}

// Append adds a turn to conversation id.
func (s *Store) Append(id int, t rpc.Turn) (rpc.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.read(id)
	if err != nil {
		return c, err
	}
	if t.Time.IsZero() {
		t.Time = time.Now()
	}
	c.Turns = append(c.Turns, t)
	c.Updated = t.Time
	return c, s.write(c)
}

func (s *Store) Get(id int) (rpc.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.read(id)
}

// List returns every conversation, most recently updated first.
func (s *Store) List() []rpc.ConversationInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []rpc.ConversationInfo{}
	for _, id := range s.ids() {
		c, err := s.read(id)
		if err != nil {
			continue
		}
		out = append(out, rpc.ConversationInfo{ID: c.ID, Kind: c.Kind, Title: c.Title, Turns: len(c.Turns), Updated: c.Updated})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Updated.Equal(out[j].Updated) {
			return out[i].Updated.After(out[j].Updated)
		}
		return out[i].ID > out[j].ID
	})
	return out
}

// Latest is the most recently updated conversation of kind, or 0.
func (s *Store) Latest(kind string) int {
	for _, c := range s.List() {
		if c.Kind == kind {
			return c.ID
		}
	}
	return 0
}

func (s *Store) Delete(id int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Remove(s.path(id)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("no conversation %d", id)
		}
		return err
	}
	return nil
}

func (s *Store) read(id int) (rpc.Conversation, error) {
	var c rpc.Conversation
	data, err := os.ReadFile(s.path(id))
	if errors.Is(err, os.ErrNotExist) {
		return c, fmt.Errorf("no conversation %d", id)
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return c, fmt.Errorf("conversation %d: %w", id, err)
	}
	return c, nil
}

// write replaces the file atomically, so a crash never leaves half a file.
func (s *Store) write(c rpc.Conversation) error {
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path(c.ID) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path(c.ID))
}
