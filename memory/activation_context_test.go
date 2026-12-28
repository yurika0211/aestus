package memory

import (
	"context"
	"slices"
	"testing"
)

func independentNote(t *testing.T, s *Store, body string, tier Tier, importance float64, opts SaveOptions) string {
	t.Helper()
	result, err := s.SaveWithOptionsResult(body, "fact", tier, importance, opts)
	if err != nil || result.ID == "" || !result.Created || result.UpdatedExisting || result.DuplicateOf != "" {
		t.Fatalf("fixture did not create an independent note: %+v %v", result, err)
	}
	return result.ID
}

// Deliberately use a different pair of concept families than the family
// outing benchmark. A repeated weather alias is still a single concept.
func TestCompoundRecallKeepsFocusedEvidence(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	save := func(text string, opts SaveOptions) string {
		t.Helper()
		return independentNote(t, s, text, TierLong, .7, opts)
	}
	both := save("Shanghai weather forecast with local radar", SaveOptions{Links: []string{"Coast"}})
	side := save("The weather forecast for a coastal resort", SaveOptions{Aliases: []string{"Coast"}, Tags: []string{"weather"}})
	state := save("Weather forecast monitoring is enabled", SaveOptions{StateKey: "station.monitoring", StateValue: "enabled"})
	separate := save("Air quality measurements on the plateau", SaveOptions{Aliases: []string{"Air Quality"}})
	ids := func(q string, accept func(Entry) bool) []string {
		t.Helper()
		hits, err := s.Recall(context.Background(), RecallRequest{Query: q, Options: SearchOptions{IncludeGraph: true, GraphDepth: 1, EntryFilter: accept}})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, h := range hits {
			out = append(out, h.Entry.ID)
		}
		return out
	}
	result := ids("上海的天气", nil)
	if !slices.Contains(result, both) || !slices.Contains(result, state) || slices.Contains(result, side) {
		t.Errorf("compound result %v", result)
	}
	if s.entries[side].AccessCount != 0 {
		t.Error("background credited as evidence")
	}
	for _, q := range []string{"天气", "上海的天气和Coast", "上海的天气，另查空气质量"} {
		want := side
		if q == "上海的天气，另查空气质量" {
			want = separate
		}
		if got := ids(q, nil); !slices.Contains(got, want) {
			t.Errorf("lost requested target %s for %q: %v", want, q, got)
		}
	}
	if got := ids("上海的天气", func(e Entry) bool { return e.ID == side }); !slices.Equal(got, []string{side}) {
		t.Errorf("invisible anchor changed evidence: %v", got)
	}
}

func TestCompoundRecallKeepsLocatedTargetsAndBridges(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	save := func(text string) string {
		t.Helper()
		return independentNote(t, s, text, TierMedium, .8, SaveOptions{})
	}
	section := save("Weather notes\n\n## Schedule\n\nTesting at noon.")
	inline := save("Weather forecast and sea conditions near the islands.")
	save("Shanghai weather forecast [[Radar network]] [[" + section + "#Schedule]] [[" + inline + "]]")
	bridge := save("Weather forecast via [[Radar network]] [[Fieldwork]]")
	target := save("Calibration instructions for [[Fieldwork]]")

	hits := s.Activate("上海的天气", ActivationOptions{IncludeGraph: true, MaxGraphDepth: 2})
	got := recallEvidenceIDs(hits)
	if !slices.Contains(got, inline) || !slices.Contains(got, target) || !slices.Contains(got, section) || slices.Contains(got, bridge) {
		t.Errorf("two-hop results: %v", got)
	}
}

func TestLexicalDeliveryEvidence(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	save := func(body string) string {
		t.Helper()
		return independentNote(t, s, body, TierLong, .8, SaveOptions{})
	}
	item := save("A consignment was dispatched from the sorting depot.")
	save("The shipment contains spare bolts.")
	save("The package manager updates plugins.")
	save("The parcel of land overlooks the river.")
	save("The speech will start at noon.")
	for _, q := range []string{"where is my shipment in transit", "can I track a parcel"} {
		hits := s.SearchWithOptions(q, SearchOptions{SkipAccessStats: true})
		if !slices.ContainsFunc(hits, func(h SearchResult) bool { return h.Entry.ID == item }) {
			t.Errorf("missing event evidence for %q", q)
		}
	}
	for _, q := range []string{"package manager", "parcel of land", "how do I trim a hedge", "when will the parade arrive"} {
		for _, h := range s.SearchWithOptions(q, SearchOptions{SkipAccessStats: true}) {
			if h.Entry.ID == item {
				t.Errorf("expanded unrelated query %q", q)
			}
		}
	}
}

// A lexical association cannot identify an order, infer its status, or
// disambiguate two otherwise plausible delivery events.
func TestDeliveryAliasNeedsAnUnambiguousEvent(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	save := func(text string) string {
		t.Helper()
		return independentNote(t, s, text, TierMedium, .7, SaveOptions{})
	}
	inTransit := save("The carrier has a shipment in transit.")
	cancelled := save("A cargo delivery was cancelled.")
	save("A freight invoice. A passenger arrived.")
	want := func(q string, expect string) {
		t.Helper()
		hits := s.Activate(q, ActivationOptions{IncludeGraph: true, MaxGraphDepth: 1})
		if expect == "" && len(hits) == 0 {
			return
		}
		if expect != "" && len(hits) == 1 && hits[0].EntryID == expect {
			return
		}
		t.Errorf("%q unexpected evidence: %v (cancelled=%s)", q, recallEvidenceIDs(hits), cancelled)
	}
	want("can I track a parcel", inTransit)
	want("can I track a parcel 7", "")
	want("track parcel X", "")
	want("track parcel A", "")
	want("track parcel Z9", "")
	want("track the red parcel", "")
	want("is a parcel of land nearby", "")
	want("when will a package manager arrive", "")
	want("track a parcel return", "")
	save("A freight delivery is due in the morning.")
	want("can I track a parcel", "")
}

func TestExpansionOriginsDoNotDuplicateASingleTopic(t *testing.T) {
	if origins := expansionGroups("花粉过敏"); len(origins) != 0 {
		t.Fatalf("overlapping topics: %v", origins)
	}
	if origins := expansionGroups("上海的天气"); origins["weather"] == 0 || origins["weather"] != origins["weather forecast"] || origins["weather"] == origins["shanghai"] {
		t.Fatalf("grouping: %v", origins)
	}
	if origins := expansionGroups("查上海；再查天气"); len(origins) != 0 {
		t.Fatalf("independent requests share suppression: %v", origins)
	}
}

func TestLexicalStatusDoesNotPromiseAnOldDelivery(t *testing.T) {
	for _, body := range []string{
		"Last summer our freight was delivered.",
		"Their cargo arrived at the depot yesterday.",
		"The shipment was returned by the courier.",
	} {
		s, err := NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		independentNote(t, s, body, TierMedium, .7, SaveOptions{})
		if got := s.Activate("when will my parcel arrive", ActivationOptions{}); len(got) != 0 {
			t.Errorf("completed event reused for a new arrival: %s", body)
		}
		s.Close()
	}
}

func TestCompoundAccessAndReopen(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const query = "上海的空气质量"
	bodies := []string{"Shanghai air quality report for the river station.", "Air quality readings from the northern mountains.", "How to prune water lilies."}
	ids := make([]string, 0, len(bodies))
	for i, text := range bodies {
		opts := SaveOptions{}
		if i == 0 {
			opts.Links = []string{"Hilltop"}
		}
		if i == 1 {
			opts.Aliases = []string{"Hilltop"}
		}
		v, err := s.SaveWithOptionsResult(text, "fact", TierMedium, .7, opts)
		if err != nil || !v.Created || v.UpdatedExisting || v.ID == "" || slices.Contains(ids, v.ID) {
			t.Fatalf("fixture %d is not independent: %v %v", i, v.ID, err)
		}
		ids = append(ids, v.ID)
	}
	check := func(store *Store, expected int) {
		t.Helper()
		for i, id := range ids {
			n := 0
			if i == 0 {
				n = expected
			}
			entry, err := store.Get(id)
			if err != nil || entry.Content != bodies[i] || int(entry.AccessCount) != n {
				t.Fatalf("wrong content or count for %d, expected %d reads: %+v %v", i, n, entry, err)
			}
		}
	}
	check(s, 0)
	for i, skip := range []bool{true, false, true, false} {
		opts := SearchOptions{Limit: 6, IncludeGraph: true, GraphDepth: 1, SkipAccessStats: skip}
		hits, err := s.Recall(context.Background(), RecallRequest{Query: query, Options: opts})
		if err != nil || len(hits) != 1 || hits[0].Entry.ID != ids[0] {
			t.Fatalf("unexpected result %v %v", hits, err)
		}
		if hits, err := s.Recall(context.Background(), RecallRequest{Query: "紫外线消毒", Options: opts}); err != nil || len(hits) > 0 {
			t.Fatalf("unexpected negative %v %v", hits, err)
		}
		check(s, (i+1)/2)
		if err := s.FlushAccessStats(); err != nil {
			t.Fatal(err)
		}
		reopened, err := NewStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		check(reopened, (i+1)/2)
		reopened.Close()
	}
}

func TestCompoundLiteralPhraseKeepsReferencedSubject(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	save := func(body string, opts SaveOptions) string {
		t.Helper()
		return independentNote(t, s, body, TierMedium, .7, opts)
	}
	target := save("Calibration instructions for the barometer.", SaveOptions{Aliases: []string{"Instrument"}})
	// Address the saved record by ID. A named concept placeholder can also own an alias.
	anchor := save("The coastal forecast uses weather sensors [["+target+"]].", SaveOptions{})
	background := save("Weather conditions at the mountain resort.", SaveOptions{Tags: []string{"weather"}})
	if target == anchor || anchor == background || background == target {
		t.Fatal("merged fixtures")
	}
	opts := ActivationOptions{IncludeGraph: true, MaxGraphDepth: 1}
	got := recallEvidenceIDs(s.Activate("coastal forecast", opts))
	if len(got) != 2 || !slices.Contains(got, anchor) || !slices.Contains(got, target) {
		t.Errorf("focused phrase: %v", got)
	}
	if !slices.Contains(recallEvidenceIDs(s.Activate("forecast", opts)), background) {
		t.Error("a single trigger lost its supporting evidence")
	}
}
