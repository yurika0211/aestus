package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestHygieneProtectsShortConceptDefinitions(t *testing.T) {
	dir := t.TempDir()
	for _, note := range []struct{ title, body string }{
		{"Aster", "Aster is measured in milliseconds."},
		{"Zircon", "Zircon"},
	} {
		raw := fmt.Sprintf("---\ntype: memory\nid: %s\nstatus: active\ncategory: concept\ntier: long\n---\n# %s\n\n## Memory\n\n%s\n", note.title, note.title, note.body)
		if err := os.WriteFile(filepath.Join(dir, note.title+".md"), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	opts := HygieneOptions{MinSeverity: "medium"}
	audit := s.AuditHygiene(opts)
	if len(audit.Findings) != 1 || audit.Findings[0].ID != "Zircon" || audit.Findings[0].Reason != "orphan_concept_stub" {
		t.Errorf("wanted only bare title, found %+v", audit.Findings)
	}
	report, err := s.DeleteDirty(opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("Aster"); err != nil || report.Deleted != 1 {
		t.Errorf("short definition was deleted: count=%d lookup=%v", report.Deleted, err)
	}
}

func TestHygieneInactiveDuplicateCannotDisplaceLiveNote(t *testing.T) {
	for _, status := range []string{"archived", "superseded"} {
		t.Run(status, func(t *testing.T) {
			dir := t.TempDir()
			for id, weight := range map[string]float64{"active": .45, status: .95} {
				raw := fmt.Sprintf("---\ntype: memory\nid: %s\ncategory: fact\ntier: medium\nimportance: %.2f\nstatus: %s\n---\n## Memory\n\nReference color is amethyst.\n", id, weight, id)
				if err := os.WriteFile(filepath.Join(dir, id+".md"), []byte(raw), 0600); err != nil {
					t.Fatal(err)
				}
			}
			s, err := NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			opts := HygieneOptions{IncludeInactive: true, MinSeverity: "medium"}
			for _, f := range s.AuditHygiene(opts).Findings {
				if f.Reason == "duplicate" {
					t.Errorf("cross-state duplicate: %+v", f)
				}
			}
			report, err := s.QuarantineDirty(opts)
			if err != nil {
				t.Fatal(err)
			}
			if got := s.Search("amethyst"); len(got) != 1 || got[0].ID != "active" || report.Quarantined != 0 {
				t.Errorf("lost only live fact: visible=%d quarantined=%d", len(got), report.Quarantined)
			}
		})
	}
}
