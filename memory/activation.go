package memory

import (
	"context"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/yurika0211/aestus/memory/policy"
)

// ActivationOptions controls memory activation. The zero value is useful for
// diagnostic callers; Search-like behavior should use DefaultActivationOptions.
type ActivationOptions struct {
	Limit        int
	IncludeGraph bool
	// EntryFilter restricts the candidate set before seed selection, graph
	// propagation, ranking and temporal state resolution. It runs under the
	// store read lock and must be pure (never call back into the Store).
	EntryFilter func(Entry) bool
	// MaxGraphDepth bounds how many hops the graph spread walks outward from the
	// seed set (breadth-first). Depth 1 matches the original single-hop spread;
	// deeper hops apply an additional decay so distant notes contribute less.
	MaxGraphDepth     int
	MaxGraphBoost     float64
	MaxGraphSeeds     int
	UpdateAccessStats bool
	Explain           bool
}

// ActivationReranker can adjust activation scores after direct/graph recall and
// before final ordering. Implementations must not mutate the store.
type ActivationReranker interface {
	RerankMemoryActivations(query string, scores []ActivationScore, now time.Time) []ActivationScore
}

// ActivationEventRecorder is optionally implemented by rerankers that want
// telemetry about final activation results.
type ActivationEventRecorder interface {
	RecordMemoryActivation(query string, scores []ActivationScore, now time.Time)
}

// ActivationFeedback captures weak supervision from downstream memory usage.
type ActivationFeedback struct {
	Query   string
	QueryID string
	Entry   Entry
	Signal  string
	Value   float64
	At      time.Time
	Keys    []string
}

// ActivationFeedbackObserver is optionally implemented by rerankers that learn
// from weak runtime feedback such as memories selected into context.
type ActivationFeedbackObserver interface {
	ObserveActivationFeedback(feedback ActivationFeedback)
}

// DefaultActivationOptions returns the behavior used by normal memory search.
func DefaultActivationOptions() ActivationOptions {
	return ActivationOptions{
		IncludeGraph:      true,
		MaxGraphDepth:     1,
		MaxGraphBoost:     0.45,
		MaxGraphSeeds:     12,
		UpdateAccessStats: true,
	}
}

// RouteActivationOptions bounds recall for deterministic routing decisions.
// Route is a read path, so it avoids access-stat persistence and keeps graph
// spread focused on the strongest directly activated seeds.
func RouteActivationOptions() ActivationOptions {
	return ActivationOptions{
		Limit:             12,
		IncludeGraph:      true,
		MaxGraphDepth:     1,
		MaxGraphBoost:     0.45,
		MaxGraphSeeds:     6,
		UpdateAccessStats: false,
	}
}

// ActivationScore explains why a memory entry was activated for a query.
type ActivationScore struct {
	EntryID     string
	Entry       Entry
	Score       float64
	Components  ActivationComponents
	Paths       []ActivationPath
	DirectScore float64
	// Excerpts names the heading or block a wikilink pointed at. The stored
	// note stays whole; callers use this to inject only that section.
	Excerpts []ActivationExcerpt
}

// ActivationExcerpt is the section a wikilink named. Missing means the heading
// or block was not in the note, so Context keeps the whole note and says so.
type ActivationExcerpt struct {
	Heading string `json:"heading,omitempty"`
	Block   string `json:"block,omitempty"`
	Context string `json:"context,omitempty"`
	Missing bool   `json:"missing,omitempty"`
}

// ActivationComponents is a decomposed score vector for memory activation.
type ActivationComponents struct {
	Lexical    float64
	Category   float64
	Tags       float64
	Aliases    float64
	Links      float64
	Importance float64
	Tier       float64
	Recency    float64
	Access     float64
	GraphBoost float64
	TidalBoost float64
}

// MatchScore returns the direct query-match portion before entry modifiers.
func (c ActivationComponents) MatchScore() float64 {
	return c.Lexical + c.Category + c.Tags + c.Aliases + c.Links
}

// ActivationPath records graph spread evidence for an activated memory.
type ActivationPath struct {
	FromID  string
	ToID    string
	Via     string
	Kind    string
	Weight  float64
	Depth   int
	Boost   float64
	Heading string
	Block   string
}

func normalizeActivationOptions(opts ActivationOptions) ActivationOptions {
	if opts.MaxGraphDepth <= 0 {
		opts.MaxGraphDepth = 1
	}
	if opts.MaxGraphBoost <= 0 {
		opts.MaxGraphBoost = 0.45
	}
	if opts.MaxGraphSeeds <= 0 {
		opts.MaxGraphSeeds = 12
	}
	return opts
}

// Activate computes query activation over active memories. It is the shared
// scoring core for Search, SearchParallel, and future explain/debug paths.
func (s *Store) Activate(query string, opts ActivationOptions) []ActivationScore {
	return s.activateWithContext(context.Background(), query, opts)
}

func (s *Store) activateWithContext(ctx context.Context, query string, opts ActivationOptions) []ActivationScore {
	if s == nil {
		return nil
	}
	opts = normalizeActivationOptions(opts)
	query = strings.TrimSpace(query)
	queryLower := strings.ToLower(query)
	queryTerms := activationQueryTerms(queryLower)
	now := time.Now()

	// Ranking reads the same snapshot regardless of the caller's accounting
	// policy. Only the short access-counter commit needs exclusive access.
	s.mu.RLock()
	activated := s.activateLocked(ctx, queryLower, queryTerms, now, opts)
	reranker := s.activationReranker
	s.mu.RUnlock()
	if len(activated) == 0 || ctx.Err() != nil {
		return []ActivationScore{}
	}
	activated = applyActivationReranker(reranker, query, activated, now)
	sortActivationScores(activated)
	if ctx.Err() != nil {
		return nil
	}
	recordActivationEvent(reranker, query, activated, now)

	if opts.UpdateAccessStats {
		s.mu.Lock()
		defer s.mu.Unlock()
		// Cancellation during a filter, reranker or lock wait must not dirty
		// Markdown. Once admitted, apply the whole batch under this lock.
		if ctx.Err() != nil {
			return nil
		}
		for _, score := range activated {
			entry := s.entries[score.EntryID]
			if entry == nil || !entryIsActive(entry, now) {
				continue
			}
			s.accessDirty[entry.ID] = true
			entry.AccessCount++
			entry.AccessedAt = now
		}
	}

	return activated
}

func recordActivationEvent(reranker ActivationReranker, query string, scores []ActivationScore, now time.Time) {
	recorder, ok := reranker.(ActivationEventRecorder)
	if !ok || recorder == nil || len(scores) == 0 {
		return
	}
	recorder.RecordMemoryActivation(query, scores, now)
}

func applyActivationReranker(reranker ActivationReranker, query string, scores []ActivationScore, now time.Time) []ActivationScore {
	if reranker == nil || len(scores) == 0 {
		return scores
	}
	reranked := reranker.RerankMemoryActivations(query, scores, now)
	if len(reranked) == 0 {
		return scores
	}
	return reranked
}

func activationScoresToEntries(scores []ActivationScore) []Entry {
	if len(scores) == 0 {
		return []Entry{}
	}
	entries := make([]Entry, len(scores))
	for i, score := range scores {
		entries[i] = score.Entry
	}
	return entries
}

func (s *Store) activateLocked(ctx context.Context, queryLower string, queryTerms []string, now time.Time, opts ActivationOptions) []ActivationScore {
	// Resolve states over the entire visible set before top-K, so a stale
	// lexical hit cannot displace the current version or influence graph spread.
	visible := make([]Entry, 0, len(s.entries))
	for _, entry := range s.entries {
		if ctx.Err() != nil {
			return nil
		}
		if entryIsActive(entry, now) && (opts.EntryFilter == nil || opts.EntryFilter(*entry)) {
			visible = append(visible, *entry)
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	active, _, _ := resolveActiveTemporalEntries(visible)
	view := &Store{entries: make(map[string]*Entry, len(active)), graph: s.graph}
	for i := range active {
		entry := &active[i]
		view.entries[entry.ID] = entry
	}
	if opts.EntryFilter != nil {
		// An invisible alias owner must not make a visible name ambiguous;
		// invisible intermediary nodes must never participate in graph walks.
		view.rebuildGraphLocked()
	}
	return view.activateCandidatesLocked(queryLower, queryTerms, now, opts)
}

func (s *Store) activateCandidatesLocked(queryLower string, queryTerms []string, now time.Time, opts ActivationOptions) []ActivationScore {
	scores := make(map[string]*ActivationScore)
	collectGraphSeeds := opts.IncludeGraph && s.graph != nil && opts.MaxGraphDepth > 0
	var graphSeeds []string
	if collectGraphSeeds {
		graphSeeds = make([]string, 0, min(opts.MaxGraphSeeds, 16))
	}

	gate := activationGate{inferred: make(map[string][]string)}
	origins := expansionGroups(queryLower)
	var scope conceptScope
	delivery := asksAboutDelivery(queryLower)
	var fallback string
	var deliveries int
	for id, e := range s.entries {
		if !entryIsActive(e, now) {
			continue
		}
		if isConceptEntry(e) {
			continue
		}
		evidence := activationEvidence{conceptEvidence: conceptEvidence{query: queryLower, origins: origins}}
		components := matchActivationEvidence(e, queryLower, queryTerms, &evidence)
		if delivery && deliveryEvidence(e.Content) {
			deliveries++
			if components.MatchScore() == 0 && deliveries == 1 {
				fallback = id
				components.Aliases = 0.16
			}
		}
		matchScore := components.MatchScore()
		if matchScore <= 0 {
			continue
		}
		components.Importance = e.Importance
		components.Tier = tierActivationMultiplier(e.Tier)
		components.Recency = e.RecencyFactor(now)
		components.Access = e.AccessBoost()
		total := matchScore * e.Weight(now) * components.Tier
		scores[id] = &ActivationScore{
			EntryID:     id,
			Entry:       *e,
			Score:       total,
			Components:  components,
			DirectScore: total,
		}
		gate.observe(id, queryLower, evidence, components)
		scope.consider(e, evidence)
	}
	// An unqualified lexical association cannot choose between shipments.
	if deliveries > 1 && fallback != "" {
		delete(scores, fallback)
	}
	rejected := gate.reject(len(queryTerms), len(s.entries))
	// A partial direct hit must not seed a walk. Set aside typed evidence
	// until the walk has had a chance to reach the other side of a rule.
	var pending map[string]*ActivationScore
	for id := range rejected {
		score := scores[id]
		if score != nil && (len(score.Entry.RoutePolicies) > 0 || score.Entry.StateKey != "") {
			if pending == nil {
				pending = make(map[string]*ActivationScore)
			}
			pending[id] = score
		}
		delete(scores, id)
	}
	// One expansion family repeated in several fields is background when
	// another visible note already connects it to the rest of the query.
	// Remove it as a seed. Explicit edges can still use it as a bridge.
	for id := range scope.background {
		if scope.isBackground(id) {
			delete(scores, id)
		}
	}
	if len(scores) == 0 && len(pending) == 0 {
		return nil
	}
	if collectGraphSeeds {
		for id := range scores {
			// Do not seed a graph from an inferred association.
			if id == fallback || rejected[id] {
				continue
			}
			graphSeeds = insertActivationSeed(graphSeeds, id, scores, opts.MaxGraphSeeds)
		}
		s.spreadActivationGraphLocked(scores, graphSeeds, now, opts, rejected)
	}

	if len(pending) > 0 {
		restorePolicyEvidence(queryLower, scores, pending)
	}
	outLimit := len(scores)
	if opts.Limit > 0 && opts.Limit < outLimit {
		outLimit = opts.Limit
	}
	out := make([]ActivationScore, 0, outLimit)
	for id, score := range scores {
		// A heading or block points to concrete evidence. A bare association
		// is not an independent match. Do this before top-K and access writes.
		if scope.isBackground(id) && len(score.Excerpts) == 0 && !s.hasInlineReference(score) {
			continue
		}
		entry := s.entries[id]
		if !entryIsActive(entry, now) {
			continue
		}
		score.Entry = *entry
		if opts.Limit > 0 {
			out = insertActivationResult(out, *score, opts.Limit)
			continue
		}
		out = append(out, *score)
	}
	return out
}

// Evaluate active, visible direct hits together with evidence reached by the
// bounded walk. A pending hit reached independently retains its graph paths.
func restorePolicyEvidence(query string, scores, pending map[string]*ActivationScore) {
	var candidates []Entry
	for id, score := range scores {
		if pending[id] == nil && (len(score.Entry.RoutePolicies) > 0 || score.Entry.StateKey != "") {
			candidates = append(candidates, score.Entry)
		}
	}
	for _, score := range pending {
		candidates = append(candidates, score.Entry)
	}
	for id := range policy.MatchingEvidence(query, candidates) {
		direct := pending[id]
		if direct == nil {
			continue
		}
		if linked := scores[id]; linked != nil {
			direct.Components.GraphBoost = linked.Components.GraphBoost
			direct.Score += linked.Components.GraphBoost
			direct.Paths = linked.Paths
			direct.Excerpts = linked.Excerpts
		}
		scores[id] = direct
	}
}

func sortActivationScores(scores []ActivationScore) {
	sort.SliceStable(scores, func(i, j int) bool {
		return activationScoreBetter(scores[i], scores[j])
	})
}

func insertActivationResult(results []ActivationScore, candidate ActivationScore, limit int) []ActivationScore {
	if limit <= 0 {
		return append(results, candidate)
	}
	insertAt := len(results)
	for i, result := range results {
		if activationScoreBetter(candidate, result) {
			insertAt = i
			break
		}
	}
	if len(results) >= limit && insertAt >= limit {
		return results
	}
	results = append(results, ActivationScore{})
	copy(results[insertAt+1:], results[insertAt:])
	results[insertAt] = candidate
	if len(results) > limit {
		results = results[:limit]
	}
	return results
}

func activationScoreBetter(left, right ActivationScore) bool {
	if left.Score == right.Score {
		return activationTieBetter(&left, &right)
	}
	return left.Score > right.Score
}

// Imported notes may share timestamps. Resolve ties before either top-K
// truncation so map traversal cannot decide which note gets expanded.
func activationTieBetter(left, right *ActivationScore) bool {
	if left.Entry.CreatedAt.Equal(right.Entry.CreatedAt) {
		return left.EntryID < right.EntryID
	}
	return left.Entry.CreatedAt.After(right.Entry.CreatedAt)
}

func insertActivationSeed(seeds []string, candidate string, scores map[string]*ActivationScore, limit int) []string {
	if candidate == "" || limit <= 0 {
		return seeds
	}
	insertAt := len(seeds)
	for i, seed := range seeds {
		if activationSeedBetter(candidate, seed, scores) {
			insertAt = i
			break
		}
	}
	if len(seeds) >= limit && insertAt >= limit {
		return seeds
	}
	seeds = append(seeds, "")
	copy(seeds[insertAt+1:], seeds[insertAt:])
	seeds[insertAt] = candidate
	if len(seeds) > limit {
		seeds = seeds[:limit]
	}
	return seeds
}

func activationSeedBetter(leftID, rightID string, scores map[string]*ActivationScore) bool {
	left := scores[leftID]
	right := scores[rightID]
	if left == nil {
		return false
	}
	if right == nil {
		return true
	}
	if left.DirectScore == right.DirectScore {
		return activationTieBetter(left, right)
	}
	return left.DirectScore > right.DirectScore
}

// Count distinct terms, so a token repeated in body, aliases and tags
// cannot masquerade as three independent pieces of evidence.
type activationEvidence struct {
	conceptEvidence
	bodyGroups     int
	literalPhrase  bool
	full, multiple bool
	first          string
}

func (e *activationEvidence) hit(term string) {
	e.observe(term)
	if e.first == "" {
		e.first = term
	} else if term != e.first {
		e.multiple = true
	}
}

type activationGate struct {
	phrase, multi bool
	partial       []string
	inferred      map[string][]string
}

func (g *activationGate) observe(id, query string, e activationEvidence, c ActivationComponents) {
	switch {
	case e.full:
		g.phrase = true
	case e.multiple:
		g.multi = true
	case e.first != "" && !containsQueryText(query, e.first):
		if c.Tags+c.Aliases+c.Links == 0 {
			g.inferred[e.first] = append(g.inferred[e.first], id)
		}
	default:
		g.partial = append(g.partial, id)
	}
}

// Compare only visible matches, before importance, access or graph bonuses
// can turn one shared token into a top seed. A single inferred word needs
// corroboration if it alone matches at least three notes and 10% of the
// corpus. Keep sparse and single-word queries usable without a strong hit.
func (g *activationGate) reject(terms, visible int) map[string]bool {
	var ids []string
	if g.phrase && terms > 1 {
		ids = g.partial
	}
	if g.multi || g.phrase {
		for _, hits := range g.inferred {
			if len(hits) >= 3 && len(hits)*10 >= visible {
				ids = append(ids, hits...)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rejected := make(map[string]bool, len(ids))
	for _, id := range ids {
		rejected[id] = true
	}
	return rejected
}

func matchActivation(e *Entry, queryLower string, queryTerms []string) ActivationComponents {
	return matchActivationEvidence(e, queryLower, queryTerms, &activationEvidence{})
}

func matchActivationEvidence(e *Entry, queryLower string, queryTerms []string, evidence *activationEvidence) ActivationComponents {
	if e == nil {
		return ActivationComponents{}
	}
	contentLower := strings.ToLower(e.Content)
	categoryLower := strings.ToLower(e.Category)
	components := ActivationComponents{}

	// A one-byte literal is a supported substring search, not a generated term.
	if queryLower != "" && (containsQueryText(contentLower, queryLower) || len(queryLower) == 1 && strings.Contains(contentLower, queryLower)) {
		evidence.full = true
		components.Lexical = 1.0
		if contentLower == queryLower {
			components.Lexical = 2.0
		}
	}
	if queryLower != "" && containsQueryText(categoryLower, queryLower) {
		evidence.full = true
		components.Category += 0.5
	}

	termHits := 0
	for _, term := range queryTerms {
		if term == "" {
			continue
		}
		if containsQueryText(contentLower, term) {
			components.Lexical += 0.22
			termHits++
			evidence.hit(term)
			continue
		}
		if containsQueryText(categoryLower, term) {
			components.Category += 0.12
			termHits++
			evidence.hit(term)
		}
	}
	evidence.bodyGroups = len(evidence.matched)
	// An exact phrase with two distinct content terms is also an anchor
	// (a modifier and its subject), even when only one word has aliases.
	evidence.literalPhrase = evidence.full && evidence.multiple && components.Lexical >= 1 && len(strings.Fields(queryLower)) > 1
	if termHits >= 2 {
		components.Lexical += 0.25
	}

	for _, tag := range e.Tags {
		tagLower := strings.ToLower(tag)
		if queryLower != "" && containsQueryText(tagLower, queryLower) {
			evidence.full = true
			components.Tags += 0.3
			break
		}
		for _, term := range queryTerms {
			if containsQueryText(tagLower, term) {
				evidence.hit(term)
				components.Tags += 0.12
				break
			}
		}
	}
	for _, alias := range e.Aliases {
		aliasLower := strings.TrimSpace(strings.ToLower(alias))
		full := containsQueryText(aliasLower, queryLower)
		if full || containsQueryText(queryLower, aliasLower) {
			evidence.full = evidence.full || full
			evidence.hit(aliasLower)
			components.Aliases += 0.5
			break
		}
		for _, term := range queryTerms {
			if containsQueryText(aliasLower, term) || containsQueryText(term, aliasLower) {
				evidence.hit(term)
				components.Aliases += 0.16
				break
			}
		}
	}
	for _, link := range e.Links {
		linkLower := strings.TrimSpace(strings.ToLower(link))
		full := containsQueryText(linkLower, queryLower)
		if full || containsQueryText(queryLower, linkLower) {
			evidence.full = evidence.full || full
			evidence.hit(linkLower)
			components.Links += 0.6
			break
		}
		for _, term := range queryTerms {
			if containsQueryText(linkLower, term) || containsQueryText(term, linkLower) {
				evidence.hit(term)
				components.Links += 0.18
				break
			}
		}
	}
	return components
}

func tierActivationMultiplier(t Tier) float64 {
	switch t {
	case TierShort:
		return 0.8
	case TierLong:
		return 1.2
	default:
		return 1.0
	}
}

// spreadActivationGraphLocked walks the graph breadth-first from the seed set,
// up to opts.MaxGraphDepth hops. A node is expanded at most once (first time
// it is reached), matching the visited-set BFS used by the standalone
// knowledge-graph activation engine in internal/rag/graph_activation.go.
func (s *Store) spreadActivationGraphLocked(scores map[string]*ActivationScore, seeds []string, now time.Time, opts ActivationOptions, rejected map[string]bool) {
	visited := make(map[string]int, len(seeds)*4)
	queue := make([]string, 0, len(seeds))
	for _, id := range seeds {
		if scores[id] == nil {
			continue
		}
		if _, seen := visited[id]; seen {
			continue
		}
		visited[id] = 0
		queue = append(queue, id)
	}

	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		depth := visited[id]
		if depth >= opts.MaxGraphDepth {
			continue
		}
		source := scores[id]
		if source == nil {
			continue
		}
		for _, targetID := range s.spreadActivationFromLocked(scores, source, id, depth+1, now, opts, rejected) {
			if _, seen := visited[targetID]; seen {
				continue
			}
			visited[targetID] = depth + 1
			queue = append(queue, targetID)
		}
	}
}

// spreadActivationFromLocked applies one hop of boost from id to its graph
// neighbors at the given depth, and returns the distinct neighbor IDs touched
// so the BFS caller can continue expanding from them.
func (s *Store) spreadActivationFromLocked(scores map[string]*ActivationScore, source *ActivationScore, id string, depth int, now time.Time, opts ActivationOptions, rejected map[string]bool) []string {
	entry := s.entries[id]
	if !entryIsActive(entry, now) {
		return nil
	}

	var touched []string
	visit := func(targetID string) {
		if targetID != "" && targetID != id {
			touched = append(touched, targetID)
		}
	}

	for _, written := range activationWikiLinks(entry) {
		link := written.Target
		for _, key := range graphKeysForLink(link) {
			// A name owned by two notes is not evidence for either of them.
			// Boosting both, or the first one registered, would surface the
			// wrong memory.
			if graphNameIsAmbiguous(s.entries, key) {
				continue
			}
			for _, targetID := range s.graph.Names[key] {
				// A heading or block names a section. That section is recalled even
				// when the note is a concept placeholder. A bare concept link is not.
				located := written.Heading != "" || written.Block != ""
				s.addActivationBoostLocked(scores, source, targetID, id, "wikilink_target", link, 0.55, depth, now, opts, located)
				s.attachActivationExcerptLocked(scores[targetID], written)
				visit(targetID)
			}
			for _, targetID := range s.graph.Backlinks[key] {
				s.addActivationBoostLocked(scores, source, targetID, id, "backlink", link, 0.35, depth, now, opts, false)
				visit(targetID)
			}
		}
	}

	for _, alias := range graphAliasesForEntry(entry) {
		key := graphKey(alias)
		for _, targetID := range s.graph.Backlinks[key] {
			s.addActivationBoostLocked(scores, source, targetID, id, "alias_backlink", alias, 0.45, depth, now, opts, false)
			visit(targetID)
		}
	}

	for _, tag := range entry.Tags {
		key := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(tag)), "#")
		for _, targetID := range s.graph.Tags[key] {
			// Keep explicit links, but don't reintroduce rejected matches by tag.
			if rejected[targetID] {
				continue
			}
			s.addActivationBoostLocked(scores, source, targetID, id, "shared_tag", tag, 0.18, depth, now, opts, false)
			visit(targetID)
		}
	}

	return touched
}

func activationWikiLinks(entry *Entry) []WikiLink {
	if entry == nil {
		return nil
	}
	links := parseWikiLinks(entry.Content)
	seen := make(map[string]bool, len(links)+len(entry.Links))
	for _, link := range links {
		seen[activationLinkKey(link)] = true
	}
	for _, raw := range entry.Links {
		link, ok := parseLinkLocator(raw)
		if !ok {
			link = WikiLink{Target: strings.TrimSpace(raw)}
		}
		if link.Target == "" || seen[activationLinkKey(link)] {
			continue
		}
		seen[activationLinkKey(link)] = true
		links = append(links, link)
	}
	return links
}

func activationLinkKey(link WikiLink) string {
	return strings.ToLower(link.Target) + "\x00" + link.Heading + "\x00" + link.Block
}

func (s *Store) attachActivationExcerptLocked(score *ActivationScore, link WikiLink) {
	if score == nil || (link.Heading == "" && link.Block == "") {
		return
	}
	for _, existing := range score.Excerpts {
		if existing.Heading == link.Heading && existing.Block == link.Block {
			return
		}
	}
	excerpt := activationExcerpt(score.Entry.Content, link.Heading, link.Block)
	score.Excerpts = append(score.Excerpts, excerpt)
	for i := range score.Paths {
		if score.Paths[i].Via == link.Target && score.Paths[i].Heading == "" && score.Paths[i].Block == "" {
			score.Paths[i].Heading = link.Heading
			score.Paths[i].Block = link.Block
			break
		}
	}
}

// ContextText is the note section to inject. A missing locator keeps the
// whole note and says the named section was not found, instead of inventing one.
func (e ActivationExcerpt) ContextText() string {
	context := strings.TrimSpace(e.Context)
	if !e.Missing {
		return context
	}
	where := excerptLocator(e.Heading, e.Block)
	if where == "" {
		return context
	}
	if context == "" {
		return "(section not found: " + where + ")"
	}
	return context + "\n(section not found: " + where + ")"
}

func excerptLocator(heading, block string) string {
	if block != "" {
		return "^" + block
	}
	return strings.TrimSpace(heading)
}

// SelectContextText returns the located section when a wikilink named one.
// Notes without a heading or block locator keep their whole body. The stored
// note is unchanged either way.
func SelectContextText(content string, excerpts []ActivationExcerpt) string {
	content = strings.TrimSpace(content)
	for _, excerpt := range excerpts {
		if excerpt.Heading == "" && excerpt.Block == "" {
			continue
		}
		if selected := excerpt.ContextText(); selected != "" {
			return selected
		}
	}
	return content
}

// activationExcerpt returns the heading or block a wikilink named. A missing
// locator falls back to the whole note and says so, rather than inventing a
// section.
func activationExcerpt(content, heading, block string) ActivationExcerpt {
	excerpt := ActivationExcerpt{Heading: heading, Block: block, Context: strings.TrimSpace(content)}
	if block != "" {
		if section, ok := blockExcerpt(content, block); ok {
			excerpt.Context = section
			return excerpt
		}
		excerpt.Missing = true
		return excerpt
	}
	if heading != "" {
		if section, ok := headingExcerpt(content, heading); ok {
			excerpt.Context = section
			return excerpt
		}
		excerpt.Missing = true
	}
	return excerpt
}

func blockExcerpt(content, block string) (string, bool) {
	lines := strings.Split(content, "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) != "^"+block {
			continue
		}
		start := i
		for start > 0 && strings.TrimSpace(lines[start-1]) == "" {
			start--
		}
		for start > 0 {
			previous := strings.TrimSpace(lines[start-1])
			if previous == "" || strings.HasPrefix(previous, "#") || strings.HasPrefix(previous, "^") {
				break
			}
			start--
		}
		return strings.TrimSpace(strings.Join(lines[start:i], "\n")), true
	}
	return "", false
}

func headingExcerpt(content, heading string) (string, bool) {
	lines := strings.Split(content, "\n")
	start := -1
	level := 0
	for i, line := range lines {
		name, ok := markdownHeading(line)
		if !ok || !strings.EqualFold(name, heading) {
			continue
		}
		start = i
		level = headingLevel(line)
		break
	}
	if start < 0 {
		return "", false
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if lvl := headingLevel(lines[i]); lvl > 0 && lvl <= level {
			end = i
			break
		}
	}
	return strings.TrimSpace(strings.Join(lines[start:end], "\n")), true
}

func markdownHeading(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	level := headingLevel(trimmed)
	if level == 0 {
		return "", false
	}
	return strings.TrimSpace(strings.TrimLeft(trimmed, "#")), true
}

func headingLevel(line string) int {
	trimmed := strings.TrimSpace(line)
	level := 0
	for _, r := range trimmed {
		if r != '#' {
			break
		}
		level++
	}
	if level == 0 || level > 6 || level >= len(trimmed) || trimmed[level] != ' ' {
		return 0
	}
	return level
}

// graphNameIsAmbiguous reports a written name that more than one note
// answers to. Memory IDs are not public names, matching the display graph.
func graphNameIsAmbiguous(entries map[string]*Entry, key string) bool {
	if key == "" {
		return false
	}
	count := 0
	seen := make(map[string]bool)
	for id, entry := range entries {
		if seen[id] {
			continue
		}
		for _, name := range graphPublicNamesForEntry(entry) {
			if graphKey(name) == key {
				seen[id] = true
				count++
				break
			}
		}
		if count > 1 {
			return true
		}
	}
	return false
}

func activationExcerptsByID(scores []ActivationScore) map[string][]ActivationExcerpt {
	if len(scores) == 0 {
		return nil
	}
	out := make(map[string][]ActivationExcerpt)
	for _, score := range scores {
		if score.EntryID == "" || len(score.Excerpts) == 0 {
			continue
		}
		out[score.EntryID] = append([]ActivationExcerpt(nil), score.Excerpts...)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func excerptsForEntries(excerpts map[string][]ActivationExcerpt, entries []Entry) map[string][]ActivationExcerpt {
	if len(excerpts) == 0 || len(entries) == 0 {
		return nil
	}
	kept := make(map[string][]ActivationExcerpt, len(entries))
	for _, entry := range entries {
		if len(excerpts[entry.ID]) == 0 {
			continue
		}
		kept[entry.ID] = excerpts[entry.ID]
	}
	if len(kept) == 0 {
		return nil
	}
	return kept
}

// graphHopDecay discounts boosts from hops beyond the first so distant notes
// contribute less than direct neighbors. Depth 1 keeps the original,
// undiscounted single-hop strength for backward compatibility.
func graphHopDecay(depth int) float64 {
	if depth <= 1 {
		return 1
	}
	return math.Pow(0.6, float64(depth-1))
}

func (s *Store) addActivationBoostLocked(scores map[string]*ActivationScore, source *ActivationScore, targetID, sourceID, kind, via string, coefficient float64, depth int, now time.Time, opts ActivationOptions, located bool) {
	if targetID == "" || targetID == sourceID {
		return
	}
	target := s.entries[targetID]
	if !entryIsActive(target, now) {
		return
	}
	if isConceptEntry(target) && !located {
		return
	}
	boost := source.Score * coefficient * graphHopDecay(depth) * max(target.Weight(now), 0.05)
	if boost <= 0 {
		return
	}

	score := scores[targetID]
	if score == nil {
		score = &ActivationScore{
			EntryID: targetID,
			Entry:   *target,
			Components: ActivationComponents{
				Importance: target.Importance,
				Tier:       tierActivationMultiplier(target.Tier),
				Recency:    target.RecencyFactor(now),
				Access:     target.AccessBoost(),
			},
		}
		scores[targetID] = score
	}
	if opts.MaxGraphBoost > 0 {
		remaining := opts.MaxGraphBoost - score.Components.GraphBoost
		if remaining <= 0 {
			return
		}
		if boost > remaining {
			boost = remaining
		}
	}
	score.Score += boost
	score.Components.GraphBoost += boost
	score.Paths = append(score.Paths, ActivationPath{
		FromID: sourceID,
		ToID:   targetID,
		Via:    strings.TrimSpace(via),
		Kind:   kind,
		Weight: coefficient,
		Depth:  depth,
		Boost:  boost,
	})
}
