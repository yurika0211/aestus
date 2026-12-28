package eval

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yurika0211/aestus/memory"
)

// TestActiveRecallWithDistractors supplements the official history lookup.
// Supply the public Oracle file explicitly. Never log questions or note text.
// The distractors are unjudged, so non-gold hits are a proxy for noise.
func TestActiveRecallWithDistractors(t *testing.T) {
	runActiveRecall(t, false)
}

// Keep temporal questions outside the calibration slice and retain dates
// for both evidence and distractors. This measures retrieval, not answers.
func TestActiveRecallTemporalWithDates(t *testing.T) {
	runActiveRecall(t, true)
}

func runActiveRecall(t *testing.T, datedTemporal bool) {
	t.Helper()
	if *longMemEvalData == "" {
		t.Skip("pass -longmemeval with the public Oracle file")
	}
	cases, err := LoadLongMemEval(resolveLongMemEvalPath(*longMemEvalData))
	if err != nil {
		t.Fatal(err)
	}
	var n, hits, total int
	var recall, rr float64
	var elapsed time.Duration
	for i, c := range cases {
		inCalibration := i%4 == 0
		if strings.HasSuffix(c.QuestionID, "_abs") {
			continue
		}
		if datedTemporal {
			if inCalibration || c.QuestionType != "temporal-reasoning" {
				continue
			}
		} else if !inCalibration {
			continue
		}
		if *longMemEvalLimit > 0 && n >= *longMemEvalLimit {
			break
		}
		if len(c.AnswerSessionIDs) == 0 || len(c.HaystackSessionIDs) != len(c.HaystackSessions) {
			t.Fatalf("invalid fixture at row %d", i)
		}
		c.HaystackSessionIDs = slices.Clone(c.HaystackSessionIDs)
		c.HaystackSessions = slices.Clone(c.HaystackSessions)
		c.HaystackDates = slices.Clone(c.HaystackDates)
		// Fix the order independently of map iteration and test execution order.
		target := len(c.HaystackSessionIDs) + 12
		for d := 1; len(c.HaystackSessionIDs) < target && d < len(cases); d++ {
			other := cases[(i+d*17)%len(cases)]
			if len(other.HaystackSessions) == 0 || len(other.HaystackSessionIDs) == 0 || slices.Contains(c.HaystackSessionIDs, other.HaystackSessionIDs[0]) {
				continue
			}
			c.HaystackSessionIDs = append(c.HaystackSessionIDs, other.HaystackSessionIDs[0])
			c.HaystackSessions = append(c.HaystackSessions, other.HaystackSessions[0])
			c.HaystackDates = append(c.HaystackDates, other.sessionDate(0))
		}
		if len(c.HaystackSessionIDs) != target {
			t.Fatal("need 12 distinct distractors per question")
		}
		if datedTemporal {
			for j := range c.HaystackSessionIDs {
				if parseLongMemEvalDate(c.sessionDate(j), time.Time{}).IsZero() {
					t.Fatalf("missing session date at row %d, session %d", i, j)
				}
			}
		} else {
			// Equal ages remove recency as a shortcut in the calibration slice.
			c.HaystackDates = nil
		}
		dir := t.TempDir()
		if err = writeLongMemEvalVault(dir, c, time.Now().Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		store, err := memory.NewStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		before := time.Now()
		out := store.SearchWithOptions(c.Question, memory.SearchOptions{Limit: 5, IncludeGraph: true, GraphDepth: 1, SkipAccessStats: true})
		elapsed += time.Since(before)
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		count := 0
		for j, v := range out {
			if slices.Contains(c.AnswerSessionIDs, sessionIDFromResult(v)) {
				if count == 0 {
					rr += 1 / float64(j+1)
				}
				count++
			}
		}
		hits += count
		total += len(out)
		recall += float64(count) / float64(len(c.AnswerSessionIDs))
		n++
	}
	if n == 0 || total == 0 {
		t.Fatal("no scored questions or results")
	}
	t.Logf("n=%d Recall@5=%.4f MRR@5=%.4f non-gold=%.4f mean=%s", n, recall/float64(n), rr/float64(n), 1-float64(hits)/float64(total), elapsed/time.Duration(n))
}
