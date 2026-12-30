package memory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func newIncrementalStore(t *testing.T) *Store {
	t.Helper()
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func checkGraph(t *testing.T, s *Store) {
	t.Helper()
	fresh := &Store{entries: s.entries}
	fresh.rebuildGraphLocked()
	if !reflect.DeepEqual(s.graph, fresh.graph) {
		t.Fatalf("incremental graph = %#v, rebuild = %#v", s.graph, fresh.graph)
	}
}

func TestIncrementalGraphAndAccess(t *testing.T) {
	s := newIncrementalStore(t)
	save := func(text, alias string) SaveResult {
		r, err := s.SaveWithOptionsResult(text, "fact", TierMedium, .5, SaveOptions{Aliases: []string{alias}, Tags: []string{"shared", "#shared"}})
		if err != nil {
			t.Fatal(err)
		}
		checkGraph(t, s)
		return r
	}
	a := save("zircon specimen", "shared name")
	b := save("compare [[zircon specimen]]", "shared name")
	path := filepath.Join(s.dir, b.Path)
	fixed := time.Unix(1000000000, 0)
	if err := os.Chtimes(path, fixed, fixed); err != nil {
		t.Fatal(err)
	}
	save("zircon specimen", "gem")
	if err := s.Promote(a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SupersedeEntries([]string{a.ID}); err != nil {
		t.Fatal(err)
	}
	checkGraph(t, s)
	for i := 0; i < 3; i++ {
		s.Activate("compare", ActivationOptions{UpdateAccessStats: true})
	}
	if st, err := os.Stat(path); err != nil || !st.ModTime().Equal(fixed) {
		t.Fatal("unrelated edit or recall rewrote file")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.entries[b.ID].AccessCount != 3 || !reflect.DeepEqual(s.graph, reopened.graph) {
		t.Fatal("checkpoint differs on restart")
	}
	if err := s.Delete(a.ID); err != nil {
		t.Fatal(err)
	}
	checkGraph(t, s)
	if err := s.Delete(b.ID); err != nil {
		t.Fatal(err)
	}
	checkGraph(t, s)
}

func TestStaleEditsAndRecovery(t *testing.T) {
	s := newIncrementalStore(t)
	saved, err := s.SaveWithOptionsResult("amber", "fact", TierMedium, .5, SaveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.dir, saved.Path)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	external := strings.ReplaceAll(string(raw), "amber", "umber")
	if err := os.WriteFile(path, []byte(external), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveWithMetadata("amber", "fact", TierLong, .9, nil, []string{"Ghost Concept"}, nil); !errors.Is(err, ErrNoteConflict) {
		t.Fatal(err)
	}
	if s.Count() != 1 || s.entries[saved.ID].Tier != TierMedium || len(s.before) > 0 {
		t.Fatal("failed write leaked staged entries")
	}
	if err := s.Delete(saved.ID); !errors.Is(err, ErrNoteConflict) {
		t.Fatal(err)
	}
	if err := s.Save("unrelated", "fact"); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != external {
		t.Fatal("stale edit overwritten")
	}
	if err := os.WriteFile(filepath.Join(s.dir, ".lh-index", "broken.md"), []byte("---\ninvalid: [\n---"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".tmp", raw, 0600); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.entries[saved.ID].Content != "umber" {
		t.Fatal("external change not loaded")
	}
	if err := reopened.Promote(saved.ID); err != nil {
		t.Fatal(err)
	}
	checkGraph(t, reopened)
}

func TestDuplicateIDAndRenameReindex(t *testing.T) {
	s := newIncrementalStore(t)
	r, err := s.SaveWithOptionsResult("jade", "fact", TierMedium, .5, SaveOptions{Links: []string{"manual"}})
	if err != nil {
		t.Fatal(err)
	}
	original := filepath.Join(s.dir, r.Path)
	raw, err := os.ReadFile(original)
	if err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(s.dir, "50_Facts", "old.md")
	if err := os.WriteFile(old, raw, 0600); err != nil {
		t.Fatal(err)
	}
	s, err = NewStore(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(r.ID); err == nil {
		t.Fatal("deleted ambiguous ID")
	}
	report, err := s.RenameNotes(NoteRenameOptions{Apply: true})
	if err != nil || report.PrunedDuplicates != 1 {
		t.Fatalf("%+v %v", report, err)
	}
	checkGraph(t, s)
	if err := os.Rename(original, old); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveWithMetadata("follow [[old]]", "fact", TierMedium, .5, nil, []string{"manual"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RenameNotes(NoteRenameOptions{Apply: true}); err != nil {
		t.Fatal(err)
	}
	checkGraph(t, s)
	if len(s.graph.Backlinks["jade"]) == 0 || len(s.graph.Backlinks["manual"]) < 2 {
		t.Fatal("lost incoming or manual links")
	}
}

func TestPartialStateCommit(t *testing.T) {
	s := newIncrementalStore(t)
	req := RememberRequest{Content: "first", Category: "fact", Tier: TierMedium, Mode: WriteUpsertState, Options: SaveOptions{StateKey: "sample"}}
	r, err := s.Remember(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.dir, r.Path)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	req.Content = "second"
	if _, err := s.Remember(context.Background(), req); !errors.Is(err, ErrNoteConflict) {
		t.Fatal(err)
	}
	reopened, err := NewStore(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	if s.Count() != 2 || s.entries[r.ID].Status != "active" || !reflect.DeepEqual(s.graph, reopened.graph) {
		t.Fatal("partial commit differs on restart")
	}
}

func TestConcurrentRecallAndCheckpoint(t *testing.T) {
	s := newIncrementalStore(t)
	if err := s.Save("zircon", "fact"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Go(func() {
			for j := 0; j < 5; j++ {
				s.Search("zircon")
				if err := s.SaveWithMetadata("zircon", "fact", TierMedium, .5, []string{fmt.Sprint(i, j)}, nil, nil); err != nil {
					t.Error(err)
				}
				if err := s.FlushAccessStats(); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	checkGraph(t, s)
}
