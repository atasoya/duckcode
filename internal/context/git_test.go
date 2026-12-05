package context

import (
	"os"
	"path/filepath"
	"testing"
)

// Expect records the content an approved patch is about to write, so the save
// that follows is not treated as the user's own edit.
func TestExpectedContentIsNotASave(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	path := filepath.Join(dir, "a.go")
	os.WriteFile(path, []byte("v1"), 0o644)
	s.Expect("a.go", "v2")
	os.WriteFile(path, []byte("v2"), 0o644)
	if _, _, ok := s.RecordSave("a.go"); ok {
		t.Fatal("approved patch content was recorded as the user's save")
	}
	os.WriteFile(path, []byte("v3"), 0o644)
	if _, _, ok := s.RecordSave("a.go"); !ok {
		t.Fatal("a genuine edit was not recorded as a save")
	}
}

func TestSensitiveAndRedact(t *testing.T) {
	for f, want := range map[string]bool{".env": true, "config/.env.local": true, ".env.example": false, "keys/server.pem": true, "main.go": false} {
		if IsSensitive(f) != want {
			t.Errorf("%s: want %v", f, want)
		}
	}
	s := `token = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"`
	if FindSecret(s) == "" || Redact(s) == s {
		t.Fatal("secret not found")
	}
}

func TestStripANSI(t *testing.T) {
	if got := StripANSI("\x1b[31mFAIL\x1b[0m 10%\r100%"); got != "FAIL 10%\r100%" && got != "100%" {
		t.Fatalf("got %q", got)
	}
}

func TestAddOutputJoinsPartialLines(t *testing.T) {
	s := NewStore("/tmp")
	if got := s.AddOutput("hel"); len(got) != 0 {
		t.Fatal(got)
	}
	got := s.AddOutput("lo\nwor")
	if len(got) != 1 || got[0] != "hello" {
		t.Fatalf("%q", got)
	}
	if s.OutputTail(5) != "hello\nwor" {
		t.Fatalf("tail %q", s.OutputTail(5))
	}
}
