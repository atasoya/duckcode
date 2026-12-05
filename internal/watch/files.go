package watch

import (
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

// Files watches the repo's non-ignored directories. onSave gets repo-relative
// paths of written files, debounced; onGit fires when git metadata changes
// (commits, checkouts).
func Files(root string, onSave func(rel string), onGit func()) (func(), error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	for _, d := range repoDirs(root) {
		if err := w.Add(d); err != nil {
			log.Printf("watch %s: %v", d, err)
		}
	}
	for _, d := range []string{".git", ".git/logs"} {
		if _, err := os.Stat(filepath.Join(root, d)); err == nil {
			w.Add(filepath.Join(root, d))
		}
	}

	var mu sync.Mutex
	timers := map[string]*time.Timer{}
	debounce := func(key string, f func()) {
		mu.Lock()
		defer mu.Unlock()
		if t, ok := timers[key]; ok {
			t.Stop()
		}
		timers[key] = time.AfterFunc(200*time.Millisecond, func() {
			mu.Lock()
			delete(timers, key)
			mu.Unlock()
			f()
		})
	}

	go func() {
		for {
			select {
			case ev, ok := <-w.Events:
				if !ok {
					return
				}
				rel, err := filepath.Rel(root, ev.Name)
				if err != nil {
					continue
				}
				rel = filepath.ToSlash(rel)
				if rel == ".git" || strings.HasPrefix(rel, ".git/") {
					debounce("\x00git", onGit)
					continue
				}
				if ev.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Rename) == 0 {
					continue
				}
				info, err := os.Stat(ev.Name)
				if err != nil {
					continue
				}
				if info.IsDir() {
					if ev.Op&fsnotify.Create != 0 && !skipDir(rel) && !ignored(root, rel) {
						w.Add(ev.Name)
					}
					continue
				}
				debounce(rel, func() { onSave(rel) })
			case err, ok := <-w.Errors:
				if !ok {
					return
				}
				log.Printf("watch: %v", err)
			}
		}
	}()
	return func() { w.Close() }, nil
}

// repoDirs lists directories that hold tracked or unignored files.
func repoDirs(root string) []string {
	cmd := exec.Command("git", "ls-files", "--cached", "--others", "--exclude-standard")
	cmd.Dir = root
	out, err := cmd.Output()
	dirs := map[string]bool{root: true}
	if err == nil {
		for _, f := range strings.Split(string(out), "\n") {
			for d := filepath.Dir(f); d != "." && d != "/" && f != ""; d = filepath.Dir(d) {
				if skipDir(filepath.ToSlash(d)) {
					break
				}
				dirs[filepath.Join(root, d)] = true
			}
		}
	}
	list := make([]string, 0, len(dirs))
	for d := range dirs {
		list = append(list, d)
	}
	return list
}

func skipDir(rel string) bool {
	for _, part := range strings.Split(rel, "/") {
		switch part {
		case ".git", ".duck", "node_modules", "vendor":
			return true
		}
	}
	return false
}

func ignored(root, rel string) bool {
	cmd := exec.Command("git", "check-ignore", "-q", rel)
	cmd.Dir = root
	return cmd.Run() == nil
}
