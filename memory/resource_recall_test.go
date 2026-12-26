package memory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yurika0211/aestus/memory/resource"
)

type resourceIndexFunc func(context.Context, string, []resource.Ref) (map[resource.Ref]float64, error)

func (f resourceIndexFunc) Search(ctx context.Context, q string, refs []resource.Ref) (map[resource.Ref]float64, error) {
	return f(ctx, q, refs)
}

func TestResourceRefsArePortableAndGuarded(t *testing.T) {
	s := newIncrementalStore(t)
	a, b := resource.Ref{ID: "deck", Version: "one"}, resource.Ref{ID: "video", Version: "two"}
	opts := SaveOptions{Resources: []resource.Ref{a, a, b}}
	result, err := s.SaveWithOptionsResult("lunar survey", "fact", TierShort, .6, opts)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(s.dir, result.Path))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "resources:") || strings.Contains(string(raw), "objects/") {
		t.Fatalf("invalid refs: %s", raw)
	}
	if err := s.SaveWithOptions("lunar survey", "fact", TierShort, .6, SaveOptions{Resources: []resource.Ref{{ID: "deck", Version: "two"}}}); !errors.Is(err, resource.ErrConflict) {
		t.Fatal(err)
	}
	if err := s.Save("lunar survey", "fact"); err != nil {
		t.Fatal(err)
	}
	if err := s.Summarize([]string{result.ID}, "lossy", "fact"); err == nil {
		t.Fatal("resource note compacted")
	}
	s, err = NewStore(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	e, _ := s.Get(result.ID)
	if !slices.Equal(e.Resources, []resource.Ref{a, b}) {
		t.Fatal(e.Resources)
	}
	_, err = s.Remember(context.Background(), RememberRequest{Content: "scope", Tier: TierMedium, Options: opts, EntryFilter: func(e Entry) bool { return len(e.Resources) == 0 }})
	if err == nil {
		t.Fatal("host filter did not see proposed refs")
	}
}

func TestResourceRecallScopeFallbackAndOriginal(t *testing.T) {
	s := newIncrementalStore(t)
	r, err := resource.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	makeRef := func(id string) resource.Ref { return resource.Ref{ID: id, Version: "v1"} }
	a, b, c, hidden, denied, missing, stale := makeRef("a"), makeRef("b"), makeRef("z"), makeRef("hidden"), makeRef("denied"), makeRef("missing"), makeRef("stale")
	for _, ref := range []resource.Ref{a, b, c, hidden, denied, missing, stale} {
		category := "first"
		if ref == hidden {
			category = "second"
		}
		res, err := s.SaveWithOptionsResult("unrelated catalogue "+ref.ID, category, TierMedium, .4, SaveOptions{Resources: []resource.Ref{ref}, Tags: []string{"irrelevant"}})
		if err != nil {
			t.Fatal(err)
		}
		if ref == stale {
			if _, err := s.SupersedeEntries([]string{res.ID}); err != nil {
				t.Fatal(err)
			}
		}
		if ref == missing {
			continue
		}
		m, err := r.Import(ref, "ordinary.txt", "text/plain", strings.NewReader("count=42"), 10)
		if err != nil {
			t.Fatal(err)
		}
		if ref == b {
			low := .1
			e := resource.Evidence{Source: "fixture", GeneratorVersion: "extractor1", At: time.Now(), Confidence: &low, Location: resource.Locator{Page: 3}}
			ann := resource.Annotations{Ref: ref, SHA256: m.SHA256, Fragments: []resource.Fragment{{Kind: "ocr", Text: "zircon", Evidence: e}}, Edges: []resource.Edge{
				{Target: a, Kind: "deterministic", Relation: "includes", Evidence: e},
				{Target: c, Kind: "semantic", Relation: "similar", Evidence: e},
				{Target: hidden, Kind: "semantic", Relation: "similar", Evidence: e},
			}}
			if err := r.Annotate(ann); err != nil {
				t.Fatal(err)
			}
		}
	}
	ctx := context.Background()
	q := ResourceQuery{Query: "zircon", InitialFiles: 1, EntryFilter: func(e Entry) bool { return e.Category == "first" }, Permit: func(ref resource.Ref, l resource.Level) bool { return ref != denied && l != resource.Original }}
	q.Visual = resourceIndexFunc(func(_ context.Context, _ string, refs []resource.Ref) (map[resource.Ref]float64, error) {
		for _, ref := range []resource.Ref{hidden, denied, stale} {
			if slices.Contains(refs, ref) {
				t.Fatal("leaked ref", ref)
			}
		}
		return nil, errors.New("unavailable")
	})
	out, err := s.RecallResources(ctx, r, q)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Expanded || out.Calibrated || !slices.Equal(out.Unavailable, []string{"visual"}) || !slices.Equal(out.Broken, []resource.Ref{missing}) || len(out.Hits) != 3 {
		t.Fatalf("%+v", out)
	}
	top := out.Hits[0]
	if top.Metadata.Ref != b || top.Fragment.Location.Page != 3 || !top.Uncertain || !top.NeedsOriginal || len(top.Original) > 0 {
		t.Fatalf("%+v", top)
	}
	if out.Hits[1].Scores.Deterministic == 0 || out.Hits[2].Scores.Semantic == 0 || !out.Hits[2].Uncertain {
		t.Fatal("lost edge type", out.Hits)
	}
	q.InitialFiles = 2
	q.MaxFiles = 3
	bounded, err := s.RecallResources(ctx, r, q)
	if err != nil || bounded.Scanned != 3 || !bounded.Truncated || len(bounded.Hits) != 3 || bounded.Hits[2].Metadata.Ref != c {
		t.Fatalf("bounded expansion: %+v %v", bounded, err)
	}
	q.MaxFiles = 0
	q.Text = resourceIndexFunc(func(context.Context, string, []resource.Ref) (map[resource.Ref]float64, error) {
		return map[resource.Ref]float64{hidden: 100, b: 2}, nil
	})
	q.MaxEvidenceBytes = 1
	out, err = s.RecallResources(ctx, r, q)
	if err != nil || !out.Truncated || len(out.Hits) != 1 || out.Hits[0].Scores.Text != 2 || out.Hits[0].Fragment != nil {
		t.Fatal(out, err)
	}
	q.Window = &OriginalWindow{Ref: b, Offset: 6, Length: 2, Budget: 2}
	if _, err := s.RecallResources(ctx, r, q); !errors.Is(err, resource.ErrDenied) {
		t.Fatal(err)
	}
	q.Permit = func(resource.Ref, resource.Level) bool { return true }
	q.Conflict = true
	out, err = s.RecallResources(ctx, r, q)
	if err != nil || len(out.Hits) != 1 || string(out.Hits[0].Original) != "42" || out.Hits[0].NeedsOriginal || !out.Hits[0].Uncertain {
		t.Fatal(out, err)
	}
	q.Window.Ref = hidden
	if _, err := s.RecallResources(ctx, r, q); !errors.Is(err, resource.ErrDenied) {
		t.Fatal("cross-session read", err)
	}
	q.EntryFilter = nil
	if _, err := s.RecallResources(ctx, r, q); !errors.Is(err, resource.ErrDenied) {
		t.Fatal(err)
	}
}

func TestResourceStrongEvidenceAndExactGate(t *testing.T) {
	s := newIncrementalStore(t)
	r, err := resource.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	ref := resource.Ref{ID: "item", Version: "v1"}
	m, err := r.Import(ref, "file.jpg", "image/jpeg", strings.NewReader("fixture"), 20)
	if err != nil {
		t.Fatal(err)
	}
	confidence := .9
	e := resource.Evidence{Source: "synthetic", GeneratorVersion: "one", At: time.Now(), Confidence: &confidence}
	if err := r.Annotate(resource.Annotations{Ref: ref, SHA256: m.SHA256, Fragments: []resource.Fragment{{Kind: "summary", Text: "quartz", Evidence: e}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveWithOptions("inventory", "fact", TierMedium, .5, SaveOptions{Resources: []resource.Ref{ref}, Aliases: []string{"quartz"}}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	q := ResourceQuery{Query: "quartz", EntryFilter: func(Entry) bool { return true }, Permit: func(resource.Ref, resource.Level) bool { return true }}
	check := func(need bool) {
		t.Helper()
		out, err := s.RecallResources(ctx, r, q)
		if err != nil || len(out.Hits) != 1 || out.Hits[0].NeedsOriginal != need || out.Hits[0].Uncertain != need || out.Hits[0].Components.Aliases == 0 {
			t.Fatalf("gate=%t, %+v %v", need, out, err)
		}
		if need && (q.Exact || q.Conflict) && out.Hits[0].Fragment.Text != "" {
			t.Fatal("unverified text returned as exact evidence")
		}
	}
	check(false)
	q.Exact = true
	check(true)
	q.Exact = false
	q.Conflict = true
	check(true)
	q.Conflict = false
	q.MinConfidence = .95
	check(true)
	q.Permit = func(_ resource.Ref, level resource.Level) bool { return level == resource.MetadataOnly }
	out, err := s.RecallResources(ctx, r, q)
	if err != nil || len(out.Hits) != 1 || out.Hits[0].Fragment != nil || !out.Hits[0].Uncertain {
		t.Fatal(out, err)
	}
	q.MinScore = 100
	out, err = s.RecallResources(ctx, r, q)
	if err != nil || len(out.Hits) > 0 {
		t.Fatal("ignored threshold", out, err)
	}
	for _, text := range []string{"请查原图", "原文", "精确数值", "exact number"} {
		if !(ResourceQuery{Query: text}).requiresOriginal() {
			t.Fatal(text)
		}
	}
}
