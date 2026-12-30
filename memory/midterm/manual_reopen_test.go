package midterm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestManualConclusionAfterReopen(t *testing.T) {
	const template = "Session with 1 user messages and 0 assistant responses. User asked about: indexing."
	const token = "zephyr7926"
	for _, tc := range []struct {
		name, addition   string
		beforeSave, crlf bool
	}{
		{"plain", "\nConclusion: " + token + ".\n", false, false},
		{"saved", "\nConclusion: " + token + ".\n", true, false},
		{"manualHeading", "\n## Conclusion\n\n" + token + ".\n", false, false},
		{"savedHeading", "\n## Notes\n\n" + token + ".\n", true, false},
		{"editor", "\nConclusion: " + token + ".\n", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			s, err := NewMidTermStore(dir, 10)
			if err != nil {
				t.Fatal(err)
			}
			summary := template
			if tc.beforeSave {
				summary += tc.addition
			}
			if err := s.SaveSessionSummary(&SessionSummary{SessionID: "edited", RawSummary: summary, CreatedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, s.paths["edited"])
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			before := string(data)
			if !tc.beforeSave {
				before += tc.addition
			}
			if tc.crlf {
				before = strings.ReplaceAll(before, "\n", "\r\n")
			}
			if err := os.WriteFile(path, []byte(before), 0600); err != nil {
				t.Fatal(err)
			}
			for i := 1; i <= 2; i++ {
				reopened, err := NewMidTermStore(dir, 10)
				if err != nil {
					t.Fatal(err)
				}
				got, ok := reopened.Get("edited")
				if !ok || !strings.Contains(got.RawSummary, token) {
					t.Errorf("open %d lost conclusion", i)
				}
				if hits := reopened.SearchSummaries(token, 1); len(hits) != 1 || hits[0].SessionID != "edited" {
					t.Errorf("open %d missing conclusion in search", i)
				}
				if after, err := os.ReadFile(path); err != nil || string(after) != before {
					t.Fatal("original bytes changed")
				}
			}
		})
	}
}

func TestManualAfterGeneratedSections(t *testing.T) {
	sm := SessionSummary{SessionID: "review", RawSummary: "Reviewed the change.", KeyDecisions: []string{"Keep previous format."}, OpenQuestions: []string{"Who owns followup?"}, CodeContext: "main.go", CreatedAt: time.Now()}
	note := renderSessionSummaryNote(&sm)
	for _, extra := range []string{"", "\nPlain conclusion after the generated details.", "\n## Follow-up\n\nHandled by the documentation team."} {
		got, ok, err := decodeSessionSummaryNote([]byte(note + extra))
		if err != nil || !ok {
			t.Fatalf("decode: %v", err)
		}
		if !strings.HasPrefix(got.RawSummary, sm.RawSummary) || !strings.HasSuffix(got.RawSummary, strings.TrimSpace(extra)) {
			t.Fatalf("manual edits missing: %q", got.RawSummary)
		}
		for _, part := range []string{"Keep previous format.", "Who owns followup?", "main.go", "^session-"} {
			if strings.Contains(got.RawSummary, part) {
				t.Errorf("generated text duplicated: %q", part)
			}
		}
	}
}
