package midterm

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yurika0211/aestus/memory/shortterm"
)

func TestInlineConclusionSurvivesReopen(t *testing.T) {
	const prompt = "Session with 1 user messages and 0 assistant responses. User asked about: debugging."
	const key = "candidate releases"
	for _, tc := range []struct {
		name, suffix string
		edit         bool
	}{
		{"saved", " Conclusion recorded separately. Review confirmed stable output for both candidate releases.", false},
		{"manual", " Both candidate releases passed.", true},
		{"long", " " + strings.Repeat("resolved ", 11) + "for candidate releases.", true},
		{"cjk", " 已审核 candidate releases。", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			s, err := NewMidTermStore(dir, 10)
			if err != nil {
				t.Fatal(err)
			}
			raw := prompt
			if !tc.edit {
				raw += tc.suffix
			}
			if err := s.SaveSessionSummary(&SessionSummary{SessionID: "review", RawSummary: raw, CreatedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, s.paths["review"])
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if tc.edit {
				before = bytes.Replace(before, []byte(prompt), []byte(prompt+tc.suffix), 1)
				if err := os.WriteFile(path, before, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Chmod(path, 0400); err != nil {
				t.Fatal(err)
			}
			defer os.Chmod(path, 0600)
			fi, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			for i := 1; i <= 2; i++ {
				reopened, err := NewMidTermStore(dir, 10)
				if err != nil {
					t.Fatal(err)
				}
				got, ok := reopened.Get("review")
				if !ok || got.RawSummary != prompt+tc.suffix {
					t.Fatalf("open %d: stored text changed", i)
				}
				if hits := reopened.SearchSummaries(key, 2); len(hits) != 1 || hits[0].SessionID != "review" {
					t.Errorf("open %d: inline conclusion missing", i)
				}
				after, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(before, after) {
					t.Errorf("open %d: bytes changed", i)
				}
				info, err := os.Stat(path)
				if err != nil || info.Mode().Perm() != fi.Mode().Perm() {
					t.Errorf("open %d: permissions changed", i)
				}
			}
		})
	}
}

func TestLegacyEchoBoundaries(t *testing.T) {
	for _, questions := range [][]string{{"debugging."}, {"review v1.2.3?"}, {strings.Repeat("图", 81)}, {"first", "second"}, {"one", "two", "three", "four"}} {
		var turns []shortterm.ConversationTurn
		for _, q := range questions {
			turns = append(turns, shortterm.ConversationTurn{Role: "user", Content: q})
		}
		sm := SessionSummary{RawSummary: generateRawSummary(turns)}
		if !sm.unansweredTemplateOnly() {
			t.Errorf("generated echo was not recognized: %q", sm.RawSummary)
		}
	}
	for _, suffix := range []string{"debugging. Confirmed.", "debugging.Confirmed.", "debugging.已完成.", "debugging.\u00a0verified.", strings.Repeat("图", 81) + ".", "one; second outcome.", "问题。已经处理."} {
		sm := SessionSummary{RawSummary: "Session with 1 user messages and 0 assistant responses. User asked about: " + suffix}
		if sm.unansweredTemplateOnly() {
			t.Errorf("ambiguous annotation hidden: %q", suffix)
		}
	}
}
