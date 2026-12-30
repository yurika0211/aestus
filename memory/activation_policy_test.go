package memory

import (
	"context"
	"slices"
	"testing"
)

func TestRoutePolicySurvivesExactFact(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const query = "deploy release"
	rule := RoutePolicy{ID: "verify-deploy",
		Match:         RoutePolicyMatch{QueryAny: []string{"deploy"}, QueryNone: []string{"dry-run"}},
		RequiredTools: []RouteToolRequirement{{Name: "policy_probe"}},
		Risks:         []RouteRisk{{Name: "release_risk", Priority: 42}},
		Constraints:   []string{"Verify {{query}} before finalizing."},
	}
	saved, err := s.SaveWithOptionsResult("Deployment verification policy.", "rule", TierLong, .9, SaveOptions{Aliases: []string{"deploy"}, RoutePolicies: []RoutePolicy{rule}})
	if err != nil || !saved.Created {
		t.Fatal("independent policy required", err)
	}
	verify := func(r RouteAnalysis, expected ...string) {
		t.Helper()
		if len(r.AppliedPolicies) != 1 || r.AppliedPolicies[0].EntryID != saved.ID || r.AppliedPolicies[0].ID != rule.ID ||
			!slices.Equal(r.Constraints, []string{"Verify deploy release before finalizing."}) ||
			!slices.Equal(r.RiskFlags, []string{"release_risk"}) ||
			len(r.ToolRequirements) != 1 || r.ToolRequirements[0].Name != "policy_probe" {
			t.Fatalf("incomplete routing effects: %+v", r)
		}
		if len(r.Entries) != len(expected) {
			t.Fatalf("unexpected evidence: %v", r.Entries)
		}
		for _, id := range expected {
			if !slices.ContainsFunc(r.Entries, func(e Entry) bool { return e.ID == id }) {
				t.Errorf("missing %s", id)
			}
		}
	}
	verify(s.Route(query), saved.ID)
	fact := independentNote(t, s, "We use deploy release on Thursday.", TierLong, .6, SaveOptions{})
	weak := independentNote(t, s, "Old draft discussed deploy only.", TierLong, .99, SaveOptions{})
	ignored := rule
	ignored.ID = "not-this-request"
	ignored.Match.QueryNone = []string{"release"}
	ignoredID := independentNote(t, s, "Alternative workflow.", TierMedium, .9, SaveOptions{Aliases: []string{"deploy"}, RoutePolicies: []RoutePolicy{ignored}})
	verify(s.Route(query), saved.ID, fact)
	verify(s.RouteWithOptions(query, RouteOptions{EntryFilter: func(e Entry) bool { return e.ID == saved.ID }}), saved.ID)
	r := s.RouteWithOptions(query, RouteOptions{EntryFilter: func(e Entry) bool { return e.ID != saved.ID }})
	if len(r.AppliedPolicies) != 0 || len(r.Entries) != 1 || r.Entries[0].ID != fact {
		t.Fatal("filter changed ordinary evidence or leaked policy")
	}
	if r := s.Route("unrelated pottery"); len(r.Entries) != 0 || len(r.AppliedPolicies) != 0 {
		t.Fatal("unrelated routing")
	}
	check := func(id string, n int) {
		t.Helper()
		entry, err := s.Get(id)
		if err != nil || int(entry.AccessCount) != n {
			t.Fatalf("%s expected count %d: %v %v", id, n, entry, err)
		}
	}
	for _, id := range []string{saved.ID, fact, weak, ignoredID} {
		check(id, 0)
	}
	for i, skip := range []bool{true, false} {
		h, err := s.Recall(context.Background(), RecallRequest{Query: query, Options: SearchOptions{Limit: 6, SkipAccessStats: skip, IncludeGraph: true, GraphDepth: 1}})
		if err != nil || len(h) != 2 || h[0].Entry.ID != fact || h[1].Entry.ID != saved.ID {
			t.Fatalf("wrong fact or policy evidence %v %v", h, err)
		}
		check(saved.ID, i)
		check(fact, i)
		check(weak, 0)
		check(ignoredID, 0)
	}
}

func TestRouteOnlyKeepsMatchingStateEvidence(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const query = "open hatch"
	rule := RoutePolicy{ID: "interlock", Match: RoutePolicyMatch{QueryAll: []RouteTermGroup{{Any: []string{"open"}}, {Any: []string{"hatch"}}}, States: []RouteStateMatch{{Key: "sensor", Values: []string{"red"}}}}, Constraints: []string{"Check pressure"}}
	policyID := independentNote(t, s, "Operations manual.", TierLong, .8, SaveOptions{Aliases: []string{"open"}, RoutePolicies: []RoutePolicy{rule}})
	stateID := independentNote(t, s, "Sensor reading.", TierLong, .7, SaveOptions{Aliases: []string{"hatch"}, StateKey: "sensor", StateValue: "red"})
	independentNote(t, s, "Unrelated setting.", TierLong, .9, SaveOptions{Aliases: []string{"hatch"}, StateKey: "other", StateValue: "red"})
	fact := independentNote(t, s, "How to open hatch safely.", TierMedium, .5, SaveOptions{})
	got := s.Route(query)
	if len(got.Entries) != 3 || len(got.AppliedPolicies) != 1 || got.AppliedPolicies[0].EntryID != policyID {
		t.Fatalf("missing state-dependent policy: %+v", got)
	}
	hidden := s.RouteWithOptions(query, RouteOptions{EntryFilter: func(e Entry) bool { return e.ID != stateID }})
	if len(hidden.AppliedPolicies) != 0 || len(hidden.Entries) != 1 || hidden.Entries[0].ID != fact {
		t.Fatal("hidden state must not qualify the rule")
	}
}

// Only the ordinary fact is a graph seed. One of the policy's two pieces
// of evidence matches a single term, the other is reachable only by ID.
func TestRoutePolicyAcrossLinkedEvidence(t *testing.T) {
	for _, linkedRule := range []bool{false, true} {
		name := "linked_state"
		if linkedRule {
			name = "linked_rule"
		}
		t.Run(name, func(t *testing.T) {
			const query = "open hatch"
			dir := t.TempDir()
			s, err := NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { s.Close() }()
			rule := RoutePolicy{
				ID: "interlock",
				Match: RoutePolicyMatch{
					QueryAll: []RouteTermGroup{{Any: []string{"open"}}, {Any: []string{"hatch"}}},
					States:   []RouteStateMatch{{Key: "sensor", Values: []string{"red"}}},
				},
				Constraints:   []string{"Check pressure"},
				Risks:         []RouteRisk{{Name: "pressure_risk", Priority: 5}},
				RequiredTools: []RouteToolRequirement{{Name: "pressure_probe"}},
			}
			p := SaveOptions{RoutePolicies: []RoutePolicy{rule}}
			st := SaveOptions{StateKey: "sensor", StateValue: "red"}
			if linkedRule {
				st.Aliases = []string{"hatch"}
			} else {
				p.Aliases = []string{"open"}
			}
			pid := independentNote(t, s, "Operations manual.", TierLong, .8, p)
			sid := independentNote(t, s, "Sensor reading.", TierLong, .8, st)
			target := sid
			if linkedRule {
				target = pid
			}
			unrelated := independentNote(t, s, "Other setting.", TierLong, .95, SaveOptions{Aliases: []string{"hatch"}, StateKey: "other", StateValue: "red"})
			fact := independentNote(t, s, "How to open hatch safely. [["+target+"]]", TierLong, .8, SaveOptions{})
			for i := 0; i < 2; i++ {
				if i != 0 {
					if err := s.Close(); err != nil {
						t.Fatal(err)
					}
					s, err = NewStore(dir)
					if err != nil {
						t.Fatal(err)
					}
				}
				r := s.Route(query)
				if len(r.Entries) != 3 || len(r.AppliedPolicies) != 1 || r.AppliedPolicies[0].EntryID != pid ||
					!slices.Equal(r.Constraints, []string{"Check pressure"}) ||
					!slices.Equal(r.RiskFlags, []string{"pressure_risk"}) ||
					!slices.Equal(r.RequiredTools, []string{"pressure_probe"}) {
					t.Fatalf("pass %d: incomplete linked policy: %+v", i, r)
				}
				for _, id := range []string{pid, sid, fact} {
					if !slices.ContainsFunc(r.Entries, func(e Entry) bool { return e.ID == id }) {
						t.Errorf("missing %s", id)
					}
				}
				hidden := s.RouteWithOptions(query, RouteOptions{EntryFilter: func(e Entry) bool { return e.ID != target }})
				if len(hidden.Entries) != 1 || hidden.Entries[0].ID != fact || len(hidden.AppliedPolicies) != 0 {
					t.Fatal("hidden link supplied policy evidence")
				}
				hits, err := s.Recall(context.Background(), RecallRequest{Query: query, Options: SearchOptions{Limit: 6, SkipAccessStats: true}})
				if err != nil || len(hits) != 1 || hits[0].Entry.ID != fact {
					t.Fatalf("graph disabled: %v %v", hits, err)
				}
			}
			for i, skip := range []bool{true, false} {
				hits, err := s.Recall(context.Background(), RecallRequest{Query: query, Options: SearchOptions{Limit: 6, IncludeGraph: true, GraphDepth: 1, SkipAccessStats: skip}})
				if err != nil || len(hits) != 3 {
					t.Fatalf("recall %v %v", hits, err)
				}
				for _, id := range []string{pid, sid, fact, unrelated} {
					want := i
					if id == unrelated {
						want = 0
					}
					e, err := s.Get(id)
					if err != nil || int(e.AccessCount) != want {
						t.Fatalf("expected count %d for %s: %v %v", want, id, e, err)
					}
				}
			}
		})
	}
}
