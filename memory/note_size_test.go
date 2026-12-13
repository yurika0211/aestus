package memory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSaveRejectsNoteOverSingleFileCap(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.MaxSingleFileBytes = 2048
	if err := s.Save(strings.Repeat("a", 100), "50_Facts"); err != nil {
		t.Fatal(err)
	}
	before := noteFileSizes(t, dir)
	err = s.Save(strings.Repeat("b", 4000), "50_Facts")
	if err == nil || !strings.Contains(err.Error(), ErrNoteTooLarge.Error()) {
		t.Fatalf("oversized save error = %v", err)
	}
	after := noteFileSizes(t, dir)
	for path, size := range after {
		if size > s.MaxSingleFileBytes {
			t.Fatalf("%s is %d bytes, cap %d", path, size, s.MaxSingleFileBytes)
		}
	}
	if len(after) != len(before) {
		t.Fatalf("vault files changed on refused write: before %d after %d", len(before), len(after))
	}
	reloaded, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Search("a"); len(got) != 1 {
		t.Fatalf("reloaded notes = %+v, want the original small note", got)
	}
}

func TestOversizedSaveDoesNotPoisonLaterSaves(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.MaxSingleFileBytes = 2048

	err = s.Save(strings.Repeat("b", 4000), "50_Facts")
	if !errors.Is(err, ErrNoteTooLarge) {
		t.Fatalf("oversized save error = %v, want ErrNoteTooLarge", err)
	}
	for _, want := range []string{"4", "2048", "shorten", "split"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q is not actionable, missing %q", err, want)
		}
	}
	if len(s.entries) != 0 {
		t.Fatalf("refused note stayed in memory: %d entries", len(s.entries))
	}

	if err := s.Save("a normal fact", "50_Facts"); err != nil {
		t.Fatalf("normal save after refused save: %v", err)
	}
	if err := s.SaveShortTermTTL("another normal fact", "50_Facts", time.Hour); err != nil {
		t.Fatalf("short-term save after refused save: %v", err)
	}
	reloaded, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Search("normal fact"); len(got) != 2 {
		t.Fatalf("reloaded notes = %+v, want both normal notes", got)
	}
}

func TestOversizedShortTermSaveDoesNotPoisonLaterSaves(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.MaxSingleFileBytes = 2048
	if err := s.SaveShortTermTTL(strings.Repeat("c", 4000), "50_Facts", time.Hour); !errors.Is(err, ErrNoteTooLarge) {
		t.Fatalf("oversized short-term save error = %v, want ErrNoteTooLarge", err)
	}
	if len(s.entries) != 0 {
		t.Fatalf("refused note stayed in memory: %d entries", len(s.entries))
	}
	if err := s.Save("a normal fact", "50_Facts"); err != nil {
		t.Fatalf("normal save after refused save: %v", err)
	}
}

func TestOversizedRememberDoesNotPoisonLaterSaves(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.MaxSingleFileBytes = 2048
	ctx := context.Background()
	_, err = s.Remember(ctx, RememberRequest{Content: strings.Repeat("d", 4000), Category: "50_Facts", Tier: TierLong, Importance: 0.5})
	if !errors.Is(err, ErrNoteTooLarge) {
		t.Fatalf("oversized remember error = %v, want ErrNoteTooLarge", err)
	}
	if len(s.entries) != 0 {
		t.Fatalf("refused note stayed in memory: %d entries", len(s.entries))
	}
	if _, err := s.Remember(ctx, RememberRequest{Content: "a normal fact", Category: "50_Facts", Tier: TierLong, Importance: 0.5}); err != nil {
		t.Fatalf("normal remember after refused remember: %v", err)
	}
}

func TestOversizedMergeIsRolledBack(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.MaxSingleFileBytes = 2048
	if err := s.Save("a normal fact", "50_Facts"); err != nil {
		t.Fatal(err)
	}
	var links []string
	for i := 0; i < 300; i++ {
		links = append(links, fmt.Sprintf("Link%03d", i))
	}
	// The same content merges into the existing note; the merged links push
	// it over the cap.
	err = s.SaveWithMetadata("a normal fact", "50_Facts", TierMedium, 0.5, nil, links, nil)
	if !errors.Is(err, ErrNoteTooLarge) {
		t.Fatalf("growing merge error = %v, want ErrNoteTooLarge", err)
	}
	for _, e := range s.entries {
		if e.Category == "50_Facts" && len(e.Links) != 0 {
			t.Fatalf("refused merge left %d links on the note", len(e.Links))
		}
	}
	if err := s.Save("another fact", "50_Facts"); err != nil {
		t.Fatalf("save after refused merge: %v", err)
	}
}

func writeOversizedMemoryNote(t *testing.T, dir string, size int) string {
	t.Helper()
	noteDir := filepath.Join(dir, "50_Facts")
	if err := os.MkdirAll(noteDir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw := `---
id: mem_1_1
type: memory
tier: long
category: knowledge
importance: 0.9
created_at: 2026-10-31T00:00:00Z
accessed_at: 2026-10-31T00:00:00Z
block_id: mem-1-1
---

# big note

## Memory

` + strings.Repeat("x", size) + "\n\n^mem-1-1\n"
	path := filepath.Join(noteDir, "big note.md")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestExistingOversizedNoteIsLoadedAndNeverDuplicated(t *testing.T) {
	dir := t.TempDir()
	path := writeOversizedMemoryNote(t, dir, int(DefaultMaxSingleFileBytes)+1024)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	s, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if _, err := s.Get("mem_1_1"); err != nil {
		t.Fatalf("oversized existing note was not loaded: %v", err)
	}
	if len(s.OversizedNotes) != 1 || !strings.HasSuffix(s.OversizedNotes[0], "50_Facts/big note.md") {
		t.Fatalf("OversizedNotes = %#v", s.OversizedNotes)
	}

	// Saving unrelated notes must succeed and must neither rewrite the big
	// note nor create "big note 2.md" for it.
	for i := 0; i < 2; i++ {
		if err := s.Save(fmt.Sprintf("small fact %d", i), "50_Facts"); err != nil {
			t.Fatalf("save %d beside oversized note: %v", i, err)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("oversized note was rewritten")
	}
	files, err := filepath.Glob(filepath.Join(dir, "*", "big note*.md"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Fatalf("big note files = %v, want exactly one", files)
	}

	reloaded, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reloaded.Get("mem_1_1"); err != nil {
		t.Fatalf("oversized note lost on reload: %v", err)
	}
	if got := reloaded.Search("small fact"); len(got) != 2 {
		t.Fatalf("small notes = %+v", got)
	}
}

func noteFileSizes(t *testing.T, dir string) map[string]int64 {
	t.Helper()
	sizes := map[string]int64{}
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() || strings.ToLower(filepath.Ext(path)) != ".md" {
			return nil
		}
		sizes[path] = info.Size()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return sizes
}
