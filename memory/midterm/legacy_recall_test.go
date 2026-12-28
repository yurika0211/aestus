package midterm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yurika0211/aestus/memory/shortterm"
)

func TestSearchSkipsLegacyUnansweredTemplatesBeforeTopK(t *testing.T) {
	dir := t.TempDir()
	// Recreate the old Markdown on disk, including a generated prompt echo.
	// New saves already skip topic-only exchanges.
	now := time.Now()
	raw := strings.TrimSpace(generateRawSummary([]shortterm.ConversationTurn{{Role: "user", Content: "debugging"}}))
	for _, sm := range []SessionSummary{
		{SessionID: "echo", Topics: []string{"debugging"}, RawSummary: raw, CreatedAt: now},
		{SessionID: "header", Topics: []string{"debugging"}, RawSummary: "Session with 10 user messages and 0 assistant responses.", CreatedAt: now},
		{SessionID: "useful", Topics: []string{"debugging"}, RawSummary: "Retained conclusion", CreatedAt: now.Add(-time.Hour)},
	} {
		if err := os.WriteFile(filepath.Join(dir, sm.SessionID+".md"), []byte(renderSessionSummaryNote(&sm)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "echo.md")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		s, err := NewMidTermStore(dir, 10)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.SearchSummaries("debugging", 1); len(got) != 1 || got[0].SessionID != "useful" {
			t.Errorf("top result after open %d: %+v", i, got)
		}
		if got := s.SearchSummaries("assistant responses", 10); len(got) != 0 {
			t.Errorf("template text leaked into recall: %+v", got)
		}
		echo, ok := s.Get("echo")
		if !ok || echo.RawSummary != raw || len(s.ListAll()) != 3 {
			t.Fatal("legacy note not available for review")
		}
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != string(before) {
		t.Fatal("search changed legacy Markdown")
	}
}

func TestSearchRetainsUsefulUnansweredAndManualSummaries(t *testing.T) {
	const template = "Session with 1 user messages and 0 assistant responses. User asked about: debugging."
	s, err := NewMidTermStore(t.TempDir(), 10)
	if err != nil {
		t.Fatal(err)
	}
	notes := []SessionSummary{
		{SessionID: "decision", RawSummary: template, KeyDecisions: []string{"Use the stable channel"}},
		{SessionID: "question", RawSummary: template, OpenQuestions: []string{"Who reviews?"}},
		{SessionID: "code", RawSummary: template, CodeContext: "main.go"},
		{SessionID: "manual", RawSummary: template + "\nConclusion recorded separately."},
		{SessionID: "answered", RawSummary: "Session with 1 user messages and 1 assistant responses. User asked about: debugging. Key responses: Resolved."},
	}
	for i := range notes {
		if err := s.SaveSessionSummary(&notes[i]); err != nil {
			t.Fatal(err)
		}
	}
	if got := s.SearchSummaries("debugging", 10); len(got) != len(notes) {
		t.Fatalf("lost summaries: %+v", got)
	}
}
