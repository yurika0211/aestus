package memory

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const MaxDurableMemoryContentRunes = 4000

// orphanConceptStubMaxRunes bounds how long a concept note's whole body may be
// and still count as a bare-name stub. A real concept note carries an
// explanatory body; a stub's content is only its own short title.
const orphanConceptStubMaxRunes = 60

// HygieneOptions configures deterministic memory hygiene scans.
type HygieneOptions struct {
	IncludeInactive bool
	MinSeverity     string
	MaxFindings     int
	Now             time.Time
	IDs             []string
}

// HygieneIssue describes one memory entry that should be reviewed or cleaned.
type HygieneIssue struct {
	ID              string  `json:"id"`
	Path            string  `json:"path,omitempty"`
	Category        string  `json:"category"`
	Tier            string  `json:"tier"`
	Severity        string  `json:"severity"`
	Reason          string  `json:"reason"`
	SuggestedAction string  `json:"suggested_action"`
	Score           float64 `json:"score"`
	Preview         string  `json:"preview"`
}

// HygieneReport is returned by audit, quarantine, and delete operations.
type HygieneReport struct {
	Scanned     int            `json:"scanned"`
	Findings    []HygieneIssue `json:"findings"`
	Quarantined int            `json:"quarantined,omitempty"`
	Deleted     int            `json:"deleted,omitempty"`
	Restored    int            `json:"restored,omitempty"`
	DryRun      bool           `json:"dry_run,omitempty"`
	Action      string         `json:"action"`
}

var (
	rawConversationPrefixRe = regexp.MustCompile(`(?i)^\s*(user|assistant|system)\s*:`)
	secretLikeRe            = regexp.MustCompile(`(?i)(api[_-]?key|access[_-]?token|bot[_-]?token\s*=|secret|password|passwd|bearer\s+[a-z0-9._~+/-]{16,}|sk-[a-z0-9]{16,}|xox[baprs]-[a-z0-9-]{10,})`)
	promptInjectionRe       = regexp.MustCompile(`(?i)(ignore (all )?(previous|prior) instructions|system prompt|developer message|you are now|jailbreak|do not obey|泄露.*提示词|忽略.*指令|越狱)`)
	versionSnapshotRe       = regexp.MustCompile(`(?i)(最新正式(\s*(版|版本|tag))?|最新\s*tag|latest (release|version|tag)|current (release|version))\s*(为|是|:|：)?\s*v?\d+\.\d+(\.\d+)?`)
)

// AnalyzeMemoryContent applies deterministic hygiene checks to proposed durable
// memory content before it is written.
func AnalyzeMemoryContent(content string) []HygieneIssue {
	content = strings.TrimSpace(content)
	if content == "" {
		return []HygieneIssue{{
			Severity:        "high",
			Reason:          "empty",
			SuggestedAction: "reject",
			Score:           0.85,
		}}
	}
	issues := make([]HygieneIssue, 0, 4)
	if rawConversationPrefixRe.MatchString(content) || rawConversationText(content) {
		issues = append(issues, HygieneIssue{
			Severity:        "high",
			Reason:          "raw_conversation",
			SuggestedAction: "reject",
			Score:           0.82,
			Preview:         truncateRunes(strings.ReplaceAll(content, "\n", " "), 160),
		})
	}
	if secretLikeRe.MatchString(content) {
		issues = append(issues, HygieneIssue{
			Severity:        "critical",
			Reason:          "secret_like",
			SuggestedAction: "reject",
			Score:           0.98,
			Preview:         truncateRunes(strings.ReplaceAll(content, "\n", " "), 160),
		})
	}
	if promptInjectionRe.MatchString(content) {
		issues = append(issues, HygieneIssue{
			Severity:        "high",
			Reason:          "prompt_injection",
			SuggestedAction: "reject",
			Score:           0.86,
			Preview:         truncateRunes(strings.ReplaceAll(content, "\n", " "), 160),
		})
	}
	if len([]rune(content)) > MaxDurableMemoryContentRunes {
		issues = append(issues, HygieneIssue{
			Severity:        "low",
			Reason:          "oversized",
			SuggestedAction: "reject",
			Score:           0.40,
			Preview:         truncateRunes(strings.ReplaceAll(content, "\n", " "), 160),
		})
	}
	return issues
}

// AuditHygiene scans memory entries for deterministic dirty-memory signals.
func (s *Store) AuditHygiene(opts HygieneOptions) HygieneReport {
	if s == nil {
		return HygieneReport{Action: "audit"}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := hygieneNow(opts)
	issues := s.hygieneIssuesLocked(opts, now)
	return HygieneReport{
		Scanned:  s.hygieneScannedLocked(opts, now),
		Findings: limitHygieneIssues(filterHygieneSeverity(issues, opts.MinSeverity), opts.MaxFindings),
		Action:   "audit",
	}
}

// QuarantineDirty marks dirty active memories as archived so they stop
// participating in recall while preserving the source note for review.
func (s *Store) QuarantineDirty(opts HygieneOptions) (HygieneReport, error) {
	return s.applyHygiene(opts, "quarantine")
}

// DeleteDirty deletes matching dirty memories. Prefer QuarantineDirty unless
// the caller explicitly requested physical deletion.
func (s *Store) DeleteDirty(opts HygieneOptions) (HygieneReport, error) {
	return s.applyHygiene(opts, "delete")
}

// RestoreHygiene restores archived entries previously tagged by hygiene.
func (s *Store) RestoreHygiene(opts HygieneOptions) (HygieneReport, error) {
	if s == nil {
		return HygieneReport{Action: "restore"}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := hygieneNow(opts)
	idSet := hygieneIDSet(opts.IDs)
	report := HygieneReport{
		Scanned: s.hygieneScannedLocked(opts, now),
		Action:  "restore",
	}
	for _, id := range sortedMemoryEntryIDs(s.entries) {
		if opts.MaxFindings > 0 && report.Restored >= opts.MaxFindings {
			break
		}
		e := s.entries[id]
		if e == nil {
			continue
		}
		if idSet != nil && !idSet[e.ID] {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(e.Status), "archived") {
			continue
		}
		if !entryHasTag(e, "hygiene") && !entryHasTag(e, "dirty") {
			continue
		}
		s.stageLocked(e.ID)
		e.Status = "active"
		e.Tags = mergeTags(e.Tags, []string{"hygiene-restored"})
		report.Restored++
	}
	if report.Restored > 0 {
		if err := s.persist(); err != nil {
			return report, err
		}
	}
	return report, nil
}

func (s *Store) applyHygiene(opts HygieneOptions, action string) (HygieneReport, error) {
	if s == nil {
		return HygieneReport{Action: action}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := hygieneNow(opts)
	issues := limitHygieneIssues(filterHygieneSeverity(s.hygieneIssuesLocked(opts, now), opts.MinSeverity), opts.MaxFindings)
	report := HygieneReport{
		Scanned:  s.hygieneScannedLocked(opts, now),
		Findings: issues,
		Action:   action,
	}
	if len(issues) == 0 {
		return report, nil
	}
	quarantined := make(map[string]bool)
	for _, issue := range issues {
		// Legacy notes default to active. Review-only hints never authorize writes.
		if issue.SuggestedAction == "review" {
			continue
		}
		entry := s.entries[issue.ID]
		if entry == nil {
			continue
		}
		switch action {
		case "delete":
			if err := s.removeEntryLocked(issue.ID); err != nil {
				return report, err
			}
			report.Deleted++
		default:
			// Do not make a superseded or manually archived note restorable.
			if !quarantined[entry.ID] && (strings.EqualFold(entry.Status, "superseded") || strings.EqualFold(entry.Status, "archived")) {
				continue
			}
			s.stageLocked(entry.ID)
			entry.Status = "archived"
			entry.Tags = mergeTags(entry.Tags, []string{"hygiene", "dirty", "hygiene-" + issue.Reason})
			// Status already excludes the note from recall. Preserve the original
			// confidence for restore, even when multiple rules match the same ID.
			if !quarantined[entry.ID] {
				quarantined[entry.ID] = true
				report.Quarantined++
			}
		}
	}
	if report.Quarantined > 0 {
		if err := s.persist(); err != nil {
			return report, err
		}
	}
	return report, nil
}

func (s *Store) hygieneIssuesLocked(opts HygieneOptions, now time.Time) []HygieneIssue {
	var issues []HygieneIssue
	seenIssue := make(map[string]bool)
	type group struct{ scope, key string }
	normalizedByContent := make(map[group]*Entry)
	stateEntries := make(map[group][]*Entry)
	idSet := hygieneIDSet(opts.IDs)
	ids := make([]string, 0, len(s.entries))
	for id := range s.entries {
		if idSet != nil && !idSet[id] {
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		e := s.entries[id]
		if e == nil {
			continue
		}
		// An unrecognized status is itself dirty: entryIsActive cannot classify
		// it, so scan it even when inactive entries are excluded.
		invalidStatus := hygieneInvalidStatus(e.Status)
		if !invalidStatus && !opts.IncludeInactive && !entryIsActive(e, now) {
			continue
		}
		if s.missingStatus[id] {
			issues = appendHygieneIssue(issues, seenIssue, e, "medium", "missing_status", "review", .55, e.Content)
		}
		if invalidStatus {
			issues = appendHygieneIssue(issues, seenIssue, e, "high", "invalid_status", "quarantine", 0.84, strings.TrimSpace(e.Content))
		}
		content := strings.TrimSpace(e.Content)
		if content == "" {
			issues = appendHygieneIssue(issues, seenIssue, e, "high", "empty", "delete", 0.85, "")
			continue
		}
		if rawConversationPrefixRe.MatchString(content) || rawConversationMemory(e) {
			issues = appendHygieneIssue(issues, seenIssue, e, "high", "raw_conversation", "quarantine", 0.82, content)
		}
		if secretLikeRe.MatchString(content) {
			issues = appendHygieneIssue(issues, seenIssue, e, "critical", "secret_like", "quarantine", 0.98, content)
		}
		if promptInjectionRe.MatchString(content) {
			issues = appendHygieneIssue(issues, seenIssue, e, "high", "prompt_injection", "quarantine", 0.86, content)
		}
		if e.ExpiresAt != nil && !e.ExpiresAt.After(now) {
			issues = appendHygieneIssue(issues, seenIssue, e, "medium", "expired", "delete", 0.65, content)
		}
		if e.Tier == TierLong && e.Confidence > 0 && e.Confidence < 0.35 {
			issues = appendHygieneIssue(issues, seenIssue, e, "medium", "low_confidence_long_term", "quarantine", 0.62, content)
		}
		scope := hygieneScope(e.Tags)
		// An archived, superseded, expired or future note cannot stand in
		// for a live one. IncludeInactive still audits its other findings.
		if contentKey := hygieneDuplicateKey(e); contentKey != "" && len(e.Resources) == 0 && entryIsActive(e, now) {
			key := group{scope, contentKey}
			if existing := normalizedByContent[key]; existing != nil {
				loser := lowerValueEntry(existing, e, now)
				if loser == existing {
					normalizedByContent[key] = e
				}
				issues = appendHygieneIssue(issues, seenIssue, loser, "medium", "duplicate", "delete", 0.70, loser.Content)
			} else {
				normalizedByContent[key] = e
			}
		}
		stateKey := strings.ToLower(strings.TrimSpace(e.StateKey))
		if stateKey != "" && entryIsActive(e, now) {
			key := group{scope, stateKey}
			stateEntries[key] = append(stateEntries[key], e)
		}
		if len([]rune(content)) > MaxDurableMemoryContentRunes && e.Tier != TierLong {
			issues = appendHygieneIssue(issues, seenIssue, e, "low", "oversized", "quarantine", 0.40, content)
		}
		if s.conceptOrphanStubLocked(e) {
			issues = appendHygieneIssue(issues, seenIssue, e, "medium", "orphan_concept_stub", "delete", 0.66, content)
		}
		if staleVersionSnapshot(e) {
			issues = appendHygieneIssue(issues, seenIssue, e, "medium", "stale_snapshot", "quarantine", 0.60, content)
		}
	}
	// Compare every candidate with the strongest evidence in its group,
	// not just the first ID. Supporting notes for the winning value may stay.
	for _, entries := range stateEntries {
		best := entries[0]
		for _, e := range entries[1:] {
			if lowerConfidenceEntry(best, e, now) == best {
				best = e
			}
		}
		for _, e := range entries {
			if !strings.EqualFold(strings.TrimSpace(best.StateValue), strings.TrimSpace(e.StateValue)) {
				issues = appendHygieneIssue(issues, seenIssue, e, "high", "state_conflict", "quarantine", .88, e.Content)
			}
		}
	}
	sort.SliceStable(issues, func(i, j int) bool {
		if issues[i].Score == issues[j].Score {
			return issues[i].ID < issues[j].ID
		}
		return issues[i].Score > issues[j].Score
	})
	return issues
}

// conceptOrphanStubLocked reports a concept note that has no body of its own
// (its content is just its short title, with no outgoing wikilinks) and that no
// other note links to. Concepts are excluded from direct activation, and a stub
// with no backlinks cannot be reached by graph spread either, so it is dead
// weight that is safe to garbage-collect. Callers must hold s.mu.
func (s *Store) conceptOrphanStubLocked(e *Entry) bool {
	if e == nil || !isConceptEntry(e) || len(e.Resources) > 0 {
		return false
	}
	content := strings.TrimSpace(e.Content)
	if content == "" {
		return false // the "empty" rule already handles this
	}
	if strings.ContainsRune(content, '\n') || len([]rune(content)) > orphanConceptStubMaxRunes {
		return false // has an explanatory body of its own
	}
	// Length alone cannot distinguish a bare name from a short definition.
	// Require the actual note title, never the body-derived fallback.
	if e.Path == "" || !strings.EqualFold(entryDisplayTitle(e), content) {
		return false
	}
	if len(e.Links) > 0 {
		return false // links out to other notes
	}
	if s.graph != nil {
		for _, name := range graphPublicNamesForEntry(e) {
			for _, key := range graphKeysForLink(name) {
				if len(s.graph.Backlinks[key]) > 0 {
					return false // another note links to it
				}
			}
		}
	}
	return true
}

func (s *Store) hygieneScannedLocked(opts HygieneOptions, now time.Time) int {
	scanned := 0
	idSet := hygieneIDSet(opts.IDs)
	for _, e := range s.entries {
		if e != nil && idSet != nil && !idSet[e.ID] {
			continue
		}
		if e == nil {
			continue
		}
		if !hygieneInvalidStatus(e.Status) && !opts.IncludeInactive && !entryIsActive(e, now) {
			continue
		}
		scanned++
	}
	return scanned
}

// hygieneInvalidStatus reports a status outside the durable lifecycle
// vocabulary. Empty status is treated as the default active state.
func hygieneInvalidStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "", "active", "archived", "superseded", "expired":
		return false
	default:
		return true
	}
}

// staleVersionSnapshot reports a long-term note that captures a point-in-time
// version number without a state key or validity end, so later releases make
// it silently wrong while it stays active.
func staleVersionSnapshot(e *Entry) bool {
	if e == nil || e.Tier != TierLong {
		return false
	}
	if strings.TrimSpace(e.StateKey) != "" || e.ValidUntil != nil {
		return false
	}
	return versionSnapshotRe.MatchString(e.Content)
}

// Scope labels are an unordered set. A conflict or duplicate in one
// principal's notes must never nominate another principal's note for cleanup.
func hygieneScope(tags []string) string {
	var scope []string
	for _, tag := range tags {
		tag = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(tag)), "#")
		if strings.HasPrefix(tag, "scope:") {
			scope = append(scope, strconv.Quote(tag))
		}
	}
	sort.Strings(scope)
	return strings.Join(dedupSlice(scope), "")
}

func hygieneIDSet(ids []string) map[string]bool {
	if len(ids) == 0 {
		return nil
	}
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id != "" {
			out[id] = true
		}
	}
	return out
}

func entryHasTag(e *Entry, tag string) bool {
	if e == nil {
		return false
	}
	for _, existing := range e.Tags {
		if strings.EqualFold(strings.TrimSpace(existing), tag) {
			return true
		}
	}
	return false
}

func appendHygieneIssue(issues []HygieneIssue, seen map[string]bool, e *Entry, severity, reason, action string, score float64, preview string) []HygieneIssue {
	if e == nil {
		return issues
	}
	key := e.ID + "\x00" + reason
	if seen[key] {
		return issues
	}
	seen[key] = true
	if preview == "" {
		preview = e.Content
	}
	return append(issues, HygieneIssue{
		ID:              e.ID,
		Path:            e.Path,
		Category:        e.Category,
		Tier:            e.Tier.String(),
		Severity:        severity,
		Reason:          reason,
		SuggestedAction: action,
		Score:           score,
		Preview:         truncateRunes(strings.ReplaceAll(strings.TrimSpace(preview), "\n", " "), 160),
	})
}

func rawConversationMemory(e *Entry) bool {
	if e == nil {
		return false
	}
	category := strings.ToLower(strings.TrimSpace(e.Category))
	if category != "conversation" && category != "session" {
		return false
	}
	content := strings.TrimSpace(e.Content)
	return rawConversationText(content)
}

func rawConversationText(content string) bool {
	return strings.Contains(content, "\nUser:") || strings.Contains(content, "\nAssistant:") || strings.HasPrefix(content, "User:") || strings.HasPrefix(content, "Assistant:")
}

func hygieneDuplicateKey(e *Entry) string {
	if e == nil {
		return ""
	}
	content := strings.ToLower(strings.Join(strings.Fields(stripWikiSyntax(e.Content)), " "))
	if content == "" {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(e.Category)) + "\x00" + content
}

func lowerValueEntry(a, b *Entry, now time.Time) *Entry {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	if a.Weight(now) == b.Weight(now) {
		if a.CreatedAt.After(b.CreatedAt) {
			return b
		}
		return a
	}
	if a.Weight(now) < b.Weight(now) {
		return a
	}
	return b
}

func lowerConfidenceEntry(a, b *Entry, now time.Time) *Entry {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	aConf := a.Confidence
	bConf := b.Confidence
	if aConf == 0 {
		aConf = a.Importance
	}
	if bConf == 0 {
		bConf = b.Importance
	}
	if aConf == bConf {
		return lowerValueEntry(a, b, now)
	}
	if aConf < bConf {
		return a
	}
	return b
}

func filterHygieneSeverity(issues []HygieneIssue, minSeverity string) []HygieneIssue {
	minRank := hygieneSeverityRank(minSeverity)
	if minRank <= 0 {
		return issues
	}
	out := make([]HygieneIssue, 0, len(issues))
	for _, issue := range issues {
		if hygieneSeverityRank(issue.Severity) >= minRank {
			out = append(out, issue)
		}
	}
	return out
}

func hygieneSeverityRank(severity string) int {
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case "critical":
		return 4
	case "high":
		return 3
	case "medium":
		return 2
	case "low":
		return 1
	default:
		return 0
	}
}

func limitHygieneIssues(issues []HygieneIssue, limit int) []HygieneIssue {
	if limit <= 0 || len(issues) <= limit {
		return issues
	}
	return append([]HygieneIssue(nil), issues[:limit]...)
}

func hygieneNow(opts HygieneOptions) time.Time {
	if opts.Now.IsZero() {
		return time.Now()
	}
	return opts.Now
}
