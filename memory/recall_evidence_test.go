package memory

import (
	"slices"

	"testing"
	"time"
)

func TestRecallTermBoundaries(t *testing.T) {
	for _, q := range []string{"json schema", "spark telemetry", "how do I trim a hedge", "kidney scan"} {
		terms := extractQueryTerms(q)
		for _, e := range []Entry{
			{Content: "Outdoor supply inventory", Category: "outdoor", Tags: []string{"outdoor"}},
			{Content: "Family dinner", Aliases: []string{"son", "kid"}, Links: []string{"park"}},
			{Content: "Open documents", Aliases: []string{""}, Links: []string{" "}},
		} {
			if c := matchActivation(&e, q, terms); c.MatchScore() != 0 {
				t.Errorf("spurious hit for %q: %+v (terms %v)", q, c, terms)
			}
		}
	}
	for _, q := range []string{"son", "the park", "女儿", "kids"} {
		if terms := extractQueryTerms(q); !slices.Contains(terms, "family") && !slices.Contains(terms, "outdoor") {
			t.Errorf("lost alias for %q: %v", q, terms)
		}
	}
	for _, text := range []string{"json son", "我的son", "json-son.txt"} {
		if c := matchActivation(&Entry{Content: text}, "son", extractQueryTerms("son")); c.Lexical == 0 {
			t.Errorf("lost independent term in %q", text)
		}
	}
}

func TestRecallStrongEvidenceBeforeSeedSelection(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	save := func(body string, importance float64, opts SaveOptions) string {
		t.Helper()
		v, err := s.SaveWithOptionsResult(body, "fact", TierLong, importance, opts)
		if err != nil {
			t.Fatal(err)
		}
		return v.ID
	}
	anchor := save("Amber relay schematic [[Wiring Book]]", .2, SaveOptions{Tags: []string{"relay"}})
	linked := save("[[Wiring Book]] diagram", .8, SaveOptions{})
	weak := save("A relay appears in the unrelated history [[Spare Parts]]", .99, SaveOptions{Aliases: []string{"relay archive"}, Tags: []string{"relay"}})
	save("[[Spare Parts]] inventory", .9, SaveOptions{})
	opts := ActivationOptions{Limit: 6, IncludeGraph: true, MaxGraphSeeds: 1, UpdateAccessStats: true}
	got := s.Activate("amber relay schematic", opts)
	if len(got) != 2 || got[0].EntryID != anchor || got[1].EntryID != linked || got[1].Components.GraphBoost <= 0 {
		t.Fatalf("expected anchor + explicit link, got %v", recallEvidenceIDs(got))
	}
	if s.entries[weak].AccessCount != 0 {
		t.Error("discarded evidence counted as accessed")
	}
	opts.EntryFilter = func(e Entry) bool { return e.ID == weak }
	got = s.Activate("amber relay schematic", opts)
	if len(got) != 1 || got[0].EntryID != weak {
		t.Fatalf("hidden anchor changed visible ranking %v", recallEvidenceIDs(got))
	}
}

func recallEvidenceIDs(scores []ActivationScore) []string {
	ids := []string{}
	for _, score := range scores {
		ids = append(ids, score.EntryID)
	}
	return ids
}

func TestRecallStrongFeedbackDoesNotRefillTail(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const q = "relay status"
	cfg := DefaultTidalRerankerConfig()
	cfg.Beta = 1
	cfg.LearningRate = 1
	cfg.MaxBoost = 1
	r := NewTidalMemoryReranker(cfg)
	s.SetActivationReranker(r)
	var ids []string
	for _, tc := range []struct {
		label string
		value float64
	}{{"retired", -1}, {"replacement", 1}} {
		v, err := s.SaveWithOptionsResult("Controller state "+tc.label, tc.label, TierLong, .8, SaveOptions{Aliases: []string{q}, Tags: []string{tc.label}})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, v.ID)
		r.ObserveFeedback(TidalFeedback{Query: q, Entry: *s.entries[v.ID], Value: tc.value, At: time.Now()})
	}
	opts := ActivationOptions{Limit: 6, UpdateAccessStats: true}
	got := s.Activate(q, opts)
	if len(got) != 1 || got[0].EntryID != ids[1] || s.entries[ids[0]].AccessCount != 0 {
		t.Errorf("competing evidence %v", recallEvidenceIDs(got))
	}
	opts.EntryFilter = func(e Entry) bool { return e.ID == ids[0] }
	if got = s.Activate(q, opts); len(got) != 1 || got[0].EntryID != ids[0] {
		t.Fatal("weak feedback removed the only visible result")
	}
	s.SetActivationReranker(nil)
	if got = s.Activate(q, ActivationOptions{}); len(got) != 2 {
		t.Fatal("feedback must not change the stored notes")
	}
}

// Function words are still valid literal lookups; they should not carry
// unrelated notes into a sentence query.
func TestRecallQuestionWords(t *testing.T) {
	got := activationQueryTerms("when will the parcel arrive")
	if !slices.Equal(got, []string{"parcel", "arrive"}) {
		t.Fatalf("question terms %v", got)
	}
	if got := activationQueryTerms("the"); !slices.Equal(got, []string{"the"}) {
		t.Fatalf("literal term %v", got)
	}
	doc := Entry{Content: "The train will leave at noon."}
	if c := matchActivation(&doc, "when will the parcel arrive", got); c.MatchScore() != 0 {
		t.Fatalf("unrelated lexical hit: %+v", c)
	}
}

func TestRecallExpansionFrequencyUsesVisibleNotes(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	save := func(text string, opts SaveOptions) string {
		t.Helper()
		v, err := s.SaveWithOptionsResult(text, "fact", TierLong, .8, opts)
		if err != nil {
			t.Fatal(err)
		}
		return v.ID
	}
	anchor := save("Daughter is our child", SaveOptions{Aliases: []string{"女儿"}})
	var noise []string
	for _, suffix := range []string{"north", "west", "east", "south"} {
		noise = append(noise, save("Typeface family "+suffix, SaveOptions{}))
	}
	query := "女儿去哪里"
	if ids := recallEvidenceIDs(s.Activate(query, ActivationOptions{})); !slices.Equal(ids, []string{anchor}) {
		t.Fatalf("broad expansion spread across vault: %v", ids)
	}
	visible := ActivationOptions{EntryFilter: func(e Entry) bool { return e.ID == anchor || e.ID == noise[0] }}
	if ids := recallEvidenceIDs(s.Activate(query, visible)); len(ids) != 2 || !slices.Contains(ids, noise[0]) {
		t.Fatalf("hidden notes changed frequency: %v", ids)
	}
	// Explicit search for this term remains available across the entire vault.
	if n := len(s.Activate("family", ActivationOptions{})); n != len(noise) {
		t.Fatalf("explicit query lost notes: %d", n)
	}
}

// Scores and creation times can both tie after importing a snapshot. A
// different map traversal must not change a truncated seed or result set.
func TestActivationTiedTopKIsStable(t *testing.T) {
	scores := map[string]*ActivationScore{
		"a": {EntryID: "a", DirectScore: 1, Score: 1},
		"b": {EntryID: "b", DirectScore: 1, Score: 1},
	}
	for _, order := range [][]string{{"a", "b"}, {"b", "a"}} {
		var seeds []string
		var out []ActivationScore
		for _, id := range order {
			seeds = insertActivationSeed(seeds, id, scores, 1)
			out = insertActivationResult(out, *scores[id], 1)
		}
		if seeds[0] != "a" || out[0].EntryID != "a" {
			t.Errorf("order=%v seeds=%v result=%s", order, seeds, out[0].EntryID)
		}
	}
}
