package memory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRecallAccessStatsCancellationBoundary(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	saved, err := s.Remember(context.Background(), RememberRequest{Content: "synthetic amber fact", Category: "fact", Tier: TierMedium, Importance: .8})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, saved.Path)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	for _, skip := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		got, err := s.Recall(ctx, RecallRequest{Query: "amber", Options: SearchOptions{
			SkipAccessStats: skip, EntryFilter: func(e Entry) bool { cancel(); return true },
		}})
		cancel()
		if !errors.Is(err, context.Canceled) || len(got) != 0 {
			t.Fatalf("skip=%t: results=%d err=%v", skip, len(got), err)
		}
	}
	if err := s.FlushAccessStats(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(original) {
		t.Errorf("cancelled recall changed the note: %v", err)
	}
	for _, skip := range []bool{true, false} {
		got, err := s.Recall(context.Background(), RecallRequest{Query: "amber", Options: SearchOptions{SkipAccessStats: skip}})
		if err != nil || len(got) != 1 || got[0].Entry.ID != saved.ID {
			t.Fatalf("skip=%t: results=%d err=%v", skip, len(got), err)
		}
	}
	if err := s.FlushAccessStats(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, err := reopened.Get(saved.ID)
	if err != nil || got.AccessCount != 1 || got.Content != "synthetic amber fact" {
		t.Fatalf("expected one committed access with body intact: entry=%+v err=%v", got, err)
	}
}
