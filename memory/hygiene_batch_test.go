package memory

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/yurika0211/aestus/memory/resource"
)

func TestHygieneConflictBatchRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	conf := []float64{.55, .95, .75}
	for i, value := range []string{"amber", "jade", "violet"} {
		res, err := s.Remember(context.Background(), RememberRequest{Content: "synthetic color " + value, Category: "fact", Tier: TierLong, Importance: .6, Options: SaveOptions{StateKey: "demo.color", StateValue: value, Confidence: conf[i]}})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, res.ID)
	}
	opts := HygieneOptions{IDs: ids, MinSeverity: "high"}
	preview := s.AuditHygiene(opts)
	if len(preview.Findings) != 2 {
		t.Errorf("three competing states must yield two losers, got %+v", preview)
	}
	for _, id := range ids {
		e, err := s.Get(id)
		if err != nil || e.Status != "active" {
			t.Fatal("audit changed state")
		}
	}
	r, err := s.QuarantineDirty(opts)
	if err != nil || r.Quarantined != 2 {
		t.Errorf("batch=%+v err=%v", r, err)
	}
	winner, err := s.Get(ids[1])
	if err != nil || winner.Status != "active" {
		t.Fatal("strongest evidence was lost")
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, id := range []string{ids[2], ids[0]} {
		r, err := s.RestoreHygiene(HygieneOptions{IDs: []string{id}})
		if err != nil || r.Restored != 1 {
			t.Errorf("restore=%+v err=%v", r, err)
		}
	}
	for i, id := range ids {
		e, err := s.Get(id)
		if err != nil || e.Status != "active" || e.Confidence != conf[i] || e.StateKey != "demo.color" {
			t.Errorf("lost evidence: %+v err=%v", e, err)
		}
	}
}

func TestHygieneMultipleReasonsCountOnceAndLimitRestore(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, text := range []string{"User: alpha", "Assistant: beta"} {
		if err := s.SaveWithOptions(text, "session", TierLong, .7, SaveOptions{Confidence: .2}); err != nil {
			t.Fatal(err)
		}
	}
	opts := HygieneOptions{MinSeverity: "medium"}
	r, err := s.QuarantineDirty(opts)
	if err != nil || len(r.Findings) != 4 || r.Quarantined != 2 {
		t.Errorf("expected four reasons for two notes: %+v err=%v", r, err)
	}
	for i := 0; i < 2; i++ {
		r, err := s.RestoreHygiene(HygieneOptions{MaxFindings: 1})
		if err != nil || r.Restored != 1 {
			t.Errorf("restore limit ignored: %+v err=%v", r, err)
		}
	}
}

func TestHygieneMissingStatusIsAdvisory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "legacy.md")
	raw := "---\ntype: memory\nid: legacy\ncategory: fact\ntier: long\n---\n## Memory\n\nsynthetic legacy note\n"
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	opts := HygieneOptions{MinSeverity: "medium"}
	r := s.AuditHygiene(opts)
	if len(r.Findings) != 1 || r.Findings[0].Reason != "missing_status" || r.Findings[0].SuggestedAction != "review" {
		t.Errorf("unexpected audit: %+v", r)
	}
	if r, err := s.QuarantineDirty(opts); err != nil || r.Quarantined != 0 {
		t.Fatal("missing status must never quarantine a legacy active fact")
	}
	if r, err := s.DeleteDirty(opts); err != nil || r.Deleted != 0 {
		t.Fatal("advisory must never delete a note")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != raw {
		t.Fatal("legacy markdown modified")
	}
}

func TestHygieneIsolationAndConceptResources(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, value := range []string{"a", "b"} {
		opts := SaveOptions{Tags: []string{"scope:user:" + value}, StateKey: "display.color", StateValue: value, Confidence: .9}
		if err := s.SaveWithOptions("color "+value, "preference", TierLong, .6, opts); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range s.AuditHygiene(HygieneOptions{}).Findings {
		if f.Reason == "state_conflict" {
			t.Errorf("unrelated scopes formed a conflict: %v", f)
		}
	}
	if r := s.AuditHygiene(HygieneOptions{IDs: []string{" "}}); r.Scanned != 0 {
		t.Errorf("blank IDs broadened scope: %d", r.Scanned)
	}
	concept := &Entry{ID: "resource", Content: "Atlas", Category: "concept", Resources: []resource.Ref{{}}}
	if s.conceptOrphanStubLocked(concept) {
		t.Fatal("concept with attachment was marked for deletion")
	}
}
