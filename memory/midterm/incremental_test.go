package midterm

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSummaryIncrementalConflict(t *testing.T) {
	s, err := NewMidTermStore(t.TempDir(), 2)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	save := func(id, body string, delta time.Duration) error {
		return s.SaveSessionSummary(&SessionSummary{SessionID: id, CreatedAt: now.Add(delta), RawSummary: body})
	}
	if err := save("a", "first", 0); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.dir, s.paths["a"])
	fixed := time.Unix(1000000000, 0)
	if err := os.Chtimes(path, fixed, fixed); err != nil {
		t.Fatal(err)
	}
	if err := save("b", "second", time.Second); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(path); err != nil || !st.ModTime().Equal(fixed) {
		t.Fatal("rewrote unrelated summary")
	}
	external := []byte("external edit")
	if err := os.WriteFile(path, external, 0600); err != nil {
		t.Fatal(err)
	}
	if err := save("a", "replace", time.Minute); err == nil {
		t.Fatal("stale merge accepted")
	}
	if a, _ := s.Get("a"); a.RawSummary != "first" {
		t.Fatal("failed merge visible")
	}
	if err := s.Delete("a"); err == nil {
		t.Fatal("stale delete accepted")
	}
	if err := save("c", "third", time.Hour); err == nil {
		t.Fatal("failed eviction ignored")
	}
	if _, ok := s.Get("c"); !ok {
		t.Fatal("committed note missing")
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != string(external) {
		t.Fatal("external edit lost")
	}
}
