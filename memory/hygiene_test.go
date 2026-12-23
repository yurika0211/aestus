package memory

import (
	"strings"
	"testing"
	"time"
)

func TestAuditHygieneFindsDirtyMemory(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := store.SaveWithTier("User: hello\nAssistant: hi", "conversation", TierShort, 0.5); err != nil {
		t.Fatalf("save raw conversation: %v", err)
	}
	if err := store.SaveWithTier("Project fact: run tests before deploy", "project", TierMedium, 0.7); err != nil {
		t.Fatalf("save clean fact: %v", err)
	}

	report := store.AuditHygiene(HygieneOptions{MinSeverity: "medium"})
	if report.Scanned != 2 {
		t.Fatalf("scanned = %d, want 2", report.Scanned)
	}
	if len(report.Findings) != 1 {
		t.Fatalf("findings = %d, want 1: %+v", len(report.Findings), report.Findings)
	}
	if report.Findings[0].Reason != "raw_conversation" {
		t.Fatalf("reason = %s, want raw_conversation", report.Findings[0].Reason)
	}
}

func TestQuarantineDirtyRemovesFromRecall(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := store.SaveWithTier("Assistant: stale answer about deploy", "conversation", TierShort, 0.9); err != nil {
		t.Fatalf("save: %v", err)
	}

	report, err := store.QuarantineDirty(HygieneOptions{MinSeverity: "medium"})
	if err != nil {
		t.Fatalf("QuarantineDirty: %v", err)
	}
	if report.Quarantined != 1 {
		t.Fatalf("quarantined = %d, want 1", report.Quarantined)
	}
	if got := store.Search("deploy"); len(got) != 0 {
		t.Fatalf("quarantined memory should not be recalled: %+v", got)
	}
	auditInactive := store.AuditHygiene(HygieneOptions{IncludeInactive: true, MinSeverity: "medium"})
	if len(auditInactive.Findings) == 0 {
		t.Fatalf("expected inactive dirty memory to remain auditable")
	}
}

func TestDeleteDirtyRemovesDuplicatesAndExpired(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	expired := time.Now().Add(-time.Hour)
	if err := store.SaveWithOptions("temporary stale fact", "project", TierMedium, 0.5, SaveOptions{ExpiresAt: &expired}); err != nil {
		t.Fatalf("save expired: %v", err)
	}
	if err := store.SaveWithTier("same fact", "project", TierMedium, 0.4); err != nil {
		t.Fatalf("save duplicate 1: %v", err)
	}
	if err := store.SaveWithTier("same fact", "project", TierMedium, 0.8); err != nil {
		t.Fatalf("save duplicate 2: %v", err)
	}

	report, err := store.DeleteDirty(HygieneOptions{IncludeInactive: true, MinSeverity: "medium"})
	if err != nil {
		t.Fatalf("DeleteDirty: %v", err)
	}
	if report.Deleted == 0 {
		t.Fatalf("expected at least one deleted finding: %+v", report)
	}
	if strings.Contains(strings.ToLower(strings.TrimSpace(report.Findings[0].Reason)), "secret") {
		t.Fatalf("unexpected secret finding in duplicate/expired test: %+v", report.Findings)
	}
}

func TestHygieneGarbageCollectsOrphanConceptStubs(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	// (a) orphan bare-name concept stub -> should be flagged.
	if err := store.SaveWithTier("Orphan Concept", "concept", TierLong, 0.85); err != nil {
		t.Fatalf("save orphan stub: %v", err)
	}
	// (b) concept stub that another note links to -> must NOT be flagged.
	if err := store.SaveWithTier("Linked Concept", "concept", TierLong, 0.85); err != nil {
		t.Fatalf("save linked stub: %v", err)
	}
	if err := store.SaveWithTier("A note that mentions [[Linked Concept]] in its body.", "project", TierMedium, 0.7); err != nil {
		t.Fatalf("save linker: %v", err)
	}
	// (c) concept with a real explanatory body -> must NOT be flagged.
	if err := store.SaveWithTier("Rich Concept\n\nThis concept carries a real explanatory body that is clearly not a bare title echo.", "concept", TierLong, 0.85); err != nil {
		t.Fatalf("save rich concept: %v", err)
	}

	report := store.AuditHygiene(HygieneOptions{MinSeverity: "low"})
	var stubs []string
	for _, f := range report.Findings {
		if f.Reason == "orphan_concept_stub" {
			stubs = append(stubs, f.Preview)
		}
	}
	if len(stubs) != 1 || !strings.Contains(stubs[0], "Orphan Concept") {
		t.Fatalf("orphan_concept_stub findings = %v, want exactly one for \"Orphan Concept\"; all=%+v", stubs, report.Findings)
	}

	del, err := store.DeleteDirty(HygieneOptions{MinSeverity: "low"})
	if err != nil {
		t.Fatalf("DeleteDirty: %v", err)
	}
	if del.Deleted == 0 {
		t.Fatalf("expected the orphan concept stub to be garbage-collected: %+v", del)
	}
	if got := store.Search("Linked Concept"); len(got) == 0 {
		t.Fatalf("a linked concept must survive GC")
	}
}

func TestHygieneDetectsStateConflict(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := store.SaveWithOptions("Pollen allergy is active", "health", TierLong, 0.8, SaveOptions{StateKey: "family.daughter.pollen", StateValue: "active", Confidence: 0.8}); err != nil {
		t.Fatalf("save active: %v", err)
	}
	if err := store.SaveWithOptions("Pollen allergy is resolved", "health", TierLong, 0.9, SaveOptions{StateKey: "family.daughter.pollen", StateValue: "resolved", Confidence: 0.9}); err != nil {
		t.Fatalf("save resolved: %v", err)
	}

	report := store.AuditHygiene(HygieneOptions{MinSeverity: "high"})
	found := false
	for _, issue := range report.Findings {
		if issue.Reason == "state_conflict" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected state_conflict finding: %+v", report.Findings)
	}
}

func TestHygieneFlagsInvalidStatusEvenWhenInactive(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := store.SaveWithTier("函数式编程入门指南", "knowledge", TierMedium, 0.8); err != nil {
		t.Fatalf("save: %v", err)
	}
	for _, e := range store.entries {
		e.Status = "已整理"
	}

	report := store.AuditHygiene(HygieneOptions{MinSeverity: "high"})
	var ids []string
	for _, f := range report.Findings {
		if f.Reason == "invalid_status" {
			ids = append(ids, f.ID)
		}
	}
	if len(ids) != 1 {
		t.Fatalf("invalid_status findings = %v, want exactly one; all=%+v", ids, report.Findings)
	}
}

func TestHygieneFlagsStaleVersionSnapshot(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := store.SaveWithTier("LuckyAgent 最新正式 tag 为 v1.5.12（commit 2b6b9da，PR #97 merge）", "project", TierLong, 0.8); err != nil {
		t.Fatalf("save snapshot: %v", err)
	}
	if err := store.SaveWithTier("用户每天都会刷 LeetCode。", "profile", TierLong, 0.7); err != nil {
		t.Fatalf("save short stable fact: %v", err)
	}
	if err := store.SaveWithOptions("LuckyAgent 最新正式 tag 为 v1.5.17（merge commit 9c00074）", "project", TierLong, 0.8, SaveOptions{StateKey: "luckyagent.latest_tag", StateValue: "v1.5.17"}); err != nil {
		t.Fatalf("save stateful snapshot: %v", err)
	}

	report := store.AuditHygiene(HygieneOptions{MinSeverity: "medium"})
	var flagged []string
	for _, f := range report.Findings {
		if f.Reason == "stale_snapshot" {
			flagged = append(flagged, f.Preview)
		}
	}
	if len(flagged) != 1 || !strings.Contains(flagged[0], "v1.5.12") {
		t.Fatalf("stale_snapshot findings = %v, want exactly the stateless v1.5.12 snapshot; all=%+v", flagged, report.Findings)
	}
}
