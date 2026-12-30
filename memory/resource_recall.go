package memory

import (
	"context"
	"errors"
	"math"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/yurika0211/aestus/memory/resource"
)

// ResourceIndex is optional. The caller configures each lane independently.
// Only the query and authorized references cross this interface. An index
// must also scope its search to these versions, before limiting results.
type ResourceIndex interface {
	Search(context.Context, string, []resource.Ref) (map[resource.Ref]float64, error)
}

type ResourceQuery struct {
	Query                         string
	EntryFilter                   func(Entry) bool
	Permit                        resource.Permit
	BM25, Text, Visual            ResourceIndex
	InitialFiles, MaxFiles, Limit int
	MaxEvidenceBytes              int64
	MinScore, MinConfidence       float64
	// The host sets these flags from intent or known contradictory evidence.
	Exact, Conflict bool
	Window          *OriginalWindow
}

type OriginalWindow struct {
	Ref                    resource.Ref
	Offset, Length, Budget int64
}

type ResourceScores struct {
	Note, Graph, Metadata, Fragment, BM25, Text, Visual, Deterministic, Semantic float64
}

type ResourceHit struct {
	Metadata                 resource.Metadata
	NoteID                   string
	Components               ActivationComponents
	Scores                   ResourceScores
	Rank                     float64
	Fragment                 *resource.Fragment
	Via                      *resource.Edge
	From                     resource.Ref
	NeedsOriginal, Uncertain bool
	Original                 []byte `json:"-"`
}

type ResourceResults struct {
	Hits                []ResourceHit
	Unavailable         []string
	Broken              []resource.Ref
	Scanned             int
	Expanded, Truncated bool
	// Calibration requires independently labelled examples.
	Calibrated bool
}

func unitScore(v float64) float64 {
	if v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v / (1 + v)
}

// Rank is an uncalibrated sorting heuristic. Do not interpret it as confidence.
func (s ResourceScores) rank() float64 {
	return unitScore(s.Note) + unitScore(s.Graph) + unitScore(s.Metadata) + unitScore(s.Fragment) + unitScore(s.BM25) + unitScore(s.Text) + unitScore(s.Visual) + s.Deterministic + s.Semantic
}

func orderResourceHits(hits []*ResourceHit) {
	for _, h := range hits {
		h.Rank = h.Scores.rank()
	}
	sort.Slice(hits, func(i, j int) bool {
		a, b := hits[i], hits[j]
		if a.Rank != b.Rank {
			return a.Rank > b.Rank
		}
		x, y := a.Metadata.Ref, b.Metadata.Ref
		if x.ID != y.ID {
			return x.ID < y.ID
		}
		return x.Version < y.Version
	})
}

// resourceSeeds reuses temporal resolution and the lexical, tag, alias and
// wikilink paths without invoking the host's reranker or changing access stats.
func (s *Store) resourceSeeds(q ResourceQuery, query string, terms []string) map[resource.Ref]*ResourceHit {
	now := time.Now()
	s.mu.RLock()
	var visible []Entry
	for _, e := range s.entries {
		if entryIsActive(e, now) && q.EntryFilter(*e) {
			visible = append(visible, *e)
		}
	}
	s.mu.RUnlock()
	active, _, _ := resolveActiveTemporalEntries(visible)
	view := &Store{entries: map[string]*Entry{}}
	for i := range active {
		view.entries[active[i].ID] = &active[i]
	}
	view.rebuildGraphLocked()
	scores := map[string]ActivationScore{}
	for _, score := range view.activateCandidatesLocked(query, terms, now, normalizeActivationOptions(ActivationOptions{IncludeGraph: true, MaxGraphDepth: 1, MaxGraphSeeds: 8})) {
		scores[score.EntryID] = score
	}
	seeds := map[resource.Ref]*ResourceHit{}
	for _, e := range active {
		score := scores[e.ID]
		for _, ref := range e.Resources {
			if !q.Permit(ref, resource.MetadataOnly) {
				continue
			}
			h := seeds[ref]
			if h != nil && (h.Scores.Note+h.Scores.Graph > score.Score || h.Scores.Note+h.Scores.Graph == score.Score && h.NoteID <= e.ID) {
				continue
			}
			seeds[ref] = &ResourceHit{Metadata: resource.Metadata{Ref: ref}, NoteID: e.ID, Components: score.Components, Scores: ResourceScores{Note: score.DirectScore, Graph: score.Components.GraphBoost}}
		}
	}
	return seeds
}

func resourceMatch(text, query string, terms []string) float64 {
	text = strings.ToLower(text)
	if strings.Contains(text, query) {
		return 2
	}
	var score float64
	for _, term := range terms {
		if term != "" && strings.Contains(text, term) {
			score++
		}
	}
	return score / math.Max(1, float64(len(terms)))
}

func (q ResourceQuery) requiresOriginal() bool {
	if q.Exact || q.Conflict || q.Window != nil {
		return true
	}
	lower := strings.ToLower(q.Query)
	for _, word := range []string{"原图", "原文", "数值", "精确数字", "original image", "verbatim", "exact value", "exact number"} {
		if strings.Contains(lower, word) {
			return true
		}
	}
	return false
}

func (q *ResourceQuery) defaults() error {
	if q.EntryFilter == nil || q.Permit == nil {
		return resource.ErrDenied
	}
	if strings.TrimSpace(q.Query) == "" || q.MinConfidence < 0 || q.MinConfidence > 1 || q.MinScore < 0 || math.IsNaN(q.MinConfidence) || math.IsNaN(q.MinScore) {
		return resource.ErrInvalid
	}
	if q.MaxFiles < 0 || q.InitialFiles < 0 || q.Limit < 0 || q.MaxEvidenceBytes < 0 {
		return resource.ErrBudget
	}
	if q.MaxFiles == 0 {
		q.MaxFiles = 32
	}
	if q.InitialFiles == 0 {
		q.InitialFiles = 4
	}
	if q.Limit == 0 {
		q.Limit = 5
	}
	if q.MaxEvidenceBytes == 0 {
		q.MaxEvidenceBytes = 256 << 10
	}
	if q.MinConfidence == 0 {
		q.MinConfidence = .5
	}
	if q.MinScore == 0 {
		q.MinScore = .1
	}
	return nil
}

// RecallResources derives a fresh, scoped view. Missing models and bad
// references degrade independently. It never sends originals to an index.
func (s *Store) RecallResources(ctx context.Context, r *resource.Registry, q ResourceQuery) (ResourceResults, error) {
	var out ResourceResults
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if s == nil || r == nil {
		return out, ErrStoreUnavailable
	}
	if err := q.defaults(); err != nil {
		return out, err
	}
	query := strings.ToLower(strings.TrimSpace(q.Query))
	terms := extractQueryTerms(query)
	seeds := s.resourceSeeds(q, query, terms)
	if w := q.Window; w != nil {
		if seeds[w.Ref] == nil || !q.Permit(w.Ref, resource.Original) {
			return out, resource.ErrDenied
		}
		// A direct read never invokes optional indexes or reads other annotations.
		h := seeds[w.Ref]
		meta, err := r.Metadata(w.Ref, q.Permit)
		if err != nil {
			return out, err
		}
		data, err := r.ReadOriginal(w.Ref, q.Permit, w.Offset, w.Length, w.Budget)
		if err != nil {
			return out, err
		}
		h.Metadata = meta
		h.Original = data
		h.Uncertain = true
		out.Scanned = 1
		out.Hits = []ResourceHit{*h}
		return out, ctx.Err()
	}
	var hits []*ResourceHit
	for _, h := range seeds {
		hits = append(hits, h)
	}
	orderResourceHits(hits)
	if err := q.scoreIndexes(ctx, hits, seeds, &out); err != nil {
		return out, err
	}
	orderResourceHits(hits)
	remaining := q.MaxEvidenceBytes
	var found []*ResourceHit
	enough := false
	allow := func(ref resource.Ref, level resource.Level) bool { return seeds[ref] != nil && q.Permit(ref, level) }
	for i := range hits {
		if i >= q.MaxFiles {
			out.Truncated = true
			break
		}
		if i == q.InitialFiles {
			// Give linked candidates a chance within the same file budget, even when their metadata did not match the query.
			orderResourceHits(hits[i:])
			if enough && !q.Conflict && !slices.ContainsFunc(hits[i:], func(h *ResourceHit) bool { return h.Via != nil }) {
				out.Truncated = true
				break
			}
			out.Expanded = true
		}
		if err := ctx.Err(); err != nil {
			return out, err
		}
		h := hits[i]
		ref := h.Metadata.Ref
		out.Scanned++
		meta, err := r.Metadata(ref, allow)
		if err != nil {
			if !errors.Is(err, resource.ErrDenied) {
				out.Broken = append(out.Broken, ref)
			}
			continue
		}
		h.Metadata = meta
		h.Scores.Metadata = resourceMatch(meta.Filename+" "+meta.MIME+" "+ref.ID, query, terms)
		if allow(ref, resource.Description) {
			a, used, err := r.DescribeBounded(ref, allow, remaining)
			remaining -= used
			switch {
			case errors.Is(err, resource.ErrBudget):
				out.Truncated = true
			case err != nil && !os.IsNotExist(err):
				out.Broken = append(out.Broken, ref)
			case err == nil:
				q.matchEvidence(a, h, seeds, query, terms)
			}
		}
		if h.Fragment != nil && h.Scores.Fragment > 0 && h.Fragment.Confidence != nil && *h.Fragment.Confidence >= q.MinConfidence && h.Scores.rank() >= q.MinScore {
			enough = true
		}
		found = append(found, h)
	}
	orderResourceHits(found)
	for _, h := range found {
		if h.Rank < q.MinScore {
			continue
		}
		h.Uncertain = h.Fragment == nil || h.Fragment.Confidence == nil || *h.Fragment.Confidence < q.MinConfidence || h.Scores.Fragment == 0
		if q.requiresOriginal() && h.Fragment != nil {
			// Expose the evidence locator, withholding unverified text.
			h.Fragment.Text = ""
		}
		h.NeedsOriginal = q.requiresOriginal() || h.Uncertain
		if h.NeedsOriginal {
			h.Uncertain = true
		}
		out.Hits = append(out.Hits, *h)
		if len(out.Hits) >= q.Limit {
			break
		}
	}
	return out, ctx.Err()
}

func (q ResourceQuery) scoreIndexes(ctx context.Context, hits []*ResourceHit, seeds map[resource.Ref]*ResourceHit, out *ResourceResults) error {
	var refs []resource.Ref
	for _, h := range hits {
		if q.Permit(h.Metadata.Ref, resource.Description) {
			refs = append(refs, h.Metadata.Ref)
		}
	}
	if len(refs) == 0 {
		return nil
	}
	for _, lane := range []struct {
		name  string
		index ResourceIndex
	}{{"bm25", q.BM25}, {"text", q.Text}, {"visual", q.Visual}} {
		if lane.index == nil {
			continue
		}
		scores, err := lane.index.Search(ctx, q.Query, slices.Clone(refs))
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			out.Unavailable = append(out.Unavailable, lane.name)
			continue
		}
		for ref, v := range scores {
			h := seeds[ref]
			if h == nil || !q.Permit(ref, resource.Description) || math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			switch lane.name {
			case "bm25":
				h.Scores.BM25 = v
			case "text":
				h.Scores.Text = v
			case "visual":
				h.Scores.Visual = v
			}
		}
	}
	return nil
}

func (q ResourceQuery) matchEvidence(a resource.Annotations, h *ResourceHit, seeds map[resource.Ref]*ResourceHit, query string, terms []string) {
	for j := range a.Fragments {
		f := &a.Fragments[j]
		if v := resourceMatch(f.Text, query, terms); v > h.Scores.Fragment || h.Fragment == nil && f.Kind == "summary" {
			h.Fragment = f
			h.Scores.Fragment = v
		}
	}
	// One hop from direct matches only. An inferred link can suggest
	// another candidate but never upgrade the evidence of its target.
	direct := h.Scores
	direct.Semantic = 0
	direct.Deterministic = 0
	if direct.rank() >= q.MinScore {
		for j := range a.Edges {
			edge := &a.Edges[j]
			target := seeds[edge.Target]
			if target == nil || target == h || target.Via != nil && target.Via.Kind == "deterministic" {
				continue
			}
			if edge.Kind == "deterministic" {
				target.Scores.Deterministic = .3
				target.Scores.Semantic = 0
			} else {
				target.Scores.Semantic = .1
			}
			target.Via = edge
			target.From = h.Metadata.Ref
		}
	}
}
