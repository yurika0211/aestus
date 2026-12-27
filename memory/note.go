// Markdown note format: frontmatter, paths, wikilinks, render, and parse.
package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/yurika0211/aestus/internal/notemd"
	"github.com/yurika0211/aestus/memory/policy"
	"github.com/yurika0211/aestus/memory/resource"
)

type memoryNoteFrontmatter struct {
	Resources     []resource.Ref `yaml:"resources,omitempty"`
	ID            string         `yaml:"id"`
	Type          string         `yaml:"type"`
	Tier          string         `yaml:"tier"`
	Category      string         `yaml:"category"`
	Importance    float64        `yaml:"importance"`
	AccessCount   int            `yaml:"access_count"`
	CreatedAt     time.Time      `yaml:"created_at"`
	AccessedAt    time.Time      `yaml:"accessed_at"`
	Tags          []string       `yaml:"tags,omitempty"`
	SummaryOf     []string       `yaml:"summary_of,omitempty"`
	ExpiresAt     *time.Time     `yaml:"expires_at,omitempty"`
	Status        string         `yaml:"status,omitempty"`
	ValidFrom     time.Time      `yaml:"valid_from,omitempty"`
	ValidUntil    *time.Time     `yaml:"valid_until,omitempty"`
	Links         []string       `yaml:"links,omitempty"`
	Aliases       []string       `yaml:"aliases,omitempty"`
	StateKey      string         `yaml:"state_key,omitempty"`
	StateValue    string         `yaml:"state_value,omitempty"`
	Confidence    float64        `yaml:"confidence,omitempty"`
	Supersedes    []string       `yaml:"supersedes,omitempty"`
	RoutePolicies []RoutePolicy  `yaml:"route_policies,omitempty"`
	BlockID       string         `yaml:"block_id,omitempty"`
}

var wikiLinkPattern = regexp.MustCompile(`!?\[\[([^\]|#]+)(?:[#|][^\]]*)?\]\]`)
var blockIDPattern = notemd.BlockIDPattern

func normalizeEntryForNote(e *Entry) {
	now := time.Now()
	if e.ID == "" {
		e.ID = fmt.Sprintf("mem_%d", now.UnixNano())
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = now
	}
	if e.AccessedAt.IsZero() {
		e.AccessedAt = e.CreatedAt
	}
	if e.Status == "" {
		e.Status = "active"
	}
	if e.ValidFrom.IsZero() {
		e.ValidFrom = e.CreatedAt
	}
	if e.BlockID == "" {
		e.BlockID = blockIDForEntry(e.ID)
	}
	e.Tags = dedupSlice(e.Tags)
	e.Aliases = dedupSlice(e.Aliases)
	e.Supersedes = dedupSlice(e.Supersedes)
	if policies, err := policy.Normalize(e.RoutePolicies); err == nil {
		e.RoutePolicies = policies
	}
	e.StateKey = strings.TrimSpace(e.StateKey)
	e.StateValue = strings.TrimSpace(e.StateValue)
	if e.Confidence < 0 || e.Confidence > 1 {
		e.Confidence = clampFloat(e.Confidence, 0, 1)
	}
	e.Links = normalizeMemoryLinks(append(e.Links, extractWikiLinks(e.Content)...))
}

func blockIDForEntry(id string) string {
	id = strings.TrimSpace(id)
	id = strings.ReplaceAll(id, "_", "-")
	if id == "" {
		return "mem-block"
	}
	return id
}

func notePathForEntry(e *Entry) string {
	if strings.EqualFold(strings.TrimSpace(e.Category), "concept") {
		return conceptNotePath(e.Content)
	}
	dir := noteDirForEntry(e)
	name := humanMemoryFileBase(e) + ".md"
	return filepath.ToSlash(filepath.Join(dir, name))
}

func (s *Store) uniqueNotePathForEntry(e *Entry, used map[string]string, currentRel string) string {
	currentRel = filepath.ToSlash(strings.TrimSpace(currentRel))
	if strings.EqualFold(strings.TrimSpace(e.Status), "archived") || strings.HasPrefix(currentRel, "90_Archive/dirty/") {
		return uniqueNotePath(s.dir, "90_Archive/dirty", humanMemoryFileBase(e), used, currentRel)
	}
	if strings.EqualFold(strings.TrimSpace(e.Category), "concept") {
		return uniqueNotePath(s.dir, "70_Concepts", humanFileTitle(e.Content, "Concept"), used, currentRel)
	}
	return uniqueNotePath(s.dir, noteDirForEntry(e), humanMemoryFileBase(e), used, currentRel)
}

func uniqueNotePath(root, dir, base string, used map[string]string, currentRel string) string {
	base = humanFileTitle(base, "Memory")
	currentRel = filepath.ToSlash(strings.TrimSpace(currentRel))
	for i := 0; ; i++ {
		name := base
		if i > 0 {
			name = fmt.Sprintf("%s %d", base, i+1)
		}
		rel := filepath.ToSlash(filepath.Join(dir, name+".md"))
		if rel == currentRel {
			return rel
		}
		if _, ok := used[rel]; ok {
			continue
		}
		if root != "" {
			path := filepath.Join(root, filepath.FromSlash(rel))
			if _, err := os.Stat(path); err == nil {
				continue
			}
		}
		return rel
	}
}

func humanMemoryFileBase(e *Entry) string {
	if e == nil {
		return "Memory"
	}
	if text := firstHumanTitleLine(stripWikiSyntax(e.Content)); text != "" {
		return humanFileTitle(text, "Memory")
	}
	for _, alias := range e.Aliases {
		if strings.TrimSpace(alias) == "" {
			continue
		}
		if title := humanFileTitle(alias, ""); title != "" {
			return title
		}
	}
	for _, link := range e.Links {
		if strings.TrimSpace(link) == "" {
			continue
		}
		if title := humanFileTitle(link, ""); title != "" {
			return title
		}
	}
	if category := strings.TrimSpace(e.Category); category != "" {
		return humanFileTitle(category+" memory", "Memory")
	}
	return "Memory"
}

func firstHumanTitleLine(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		line = strings.TrimLeft(line, "#>-* \t")
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "^") || strings.HasPrefix(line, "```") {
			continue
		}
		return strings.Join(strings.Fields(line), " ")
	}
	return ""
}

func humanFileTitle(text, fallback string) string {
	text = strings.TrimSpace(stripWikiSyntax(text))
	if text == "" {
		text = strings.TrimSpace(fallback)
	}
	var b strings.Builder
	lastSpace := false
	for _, r := range text {
		if r < 32 || r == 127 || strings.ContainsRune(`<>:"/\|?*`, r) || unicode.IsSpace(r) {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	out := strings.Trim(b.String(), " .-_")
	if out == "" {
		out = strings.TrimSpace(fallback)
	}
	if out == "" {
		out = "Memory"
	}
	out = strings.Trim(truncateRunes(out, 80), " .-_")
	if out == "" {
		out = "Memory"
	}
	if windowsReservedFileTitle(out) {
		out += " note"
	}
	return out
}

func windowsReservedFileTitle(title string) bool {
	title = strings.TrimSpace(strings.TrimSuffix(title, "."))
	title = strings.ToUpper(title)
	switch title {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	for i := 1; i <= 9; i++ {
		if title == fmt.Sprintf("COM%d", i) || title == fmt.Sprintf("LPT%d", i) {
			return true
		}
	}
	return false
}

func noteDirForEntry(e *Entry) string {
	category := strings.ToLower(strings.TrimSpace(e.Category))
	switch category {
	case "identity", "preference", "profile", "user":
		return "10_Profile"
	case "project", "context", "code", "repo":
		return "20_Projects"
	case "decision", "architecture":
		return "40_Decisions"
	case "rule", "tool", "workflow":
		return "60_Rules"
	case "concept":
		return "70_Concepts"
	case "conversation", "task", "session":
		return "30_Sessions"
	case "archive":
		return "90_Archive"
	default:
		if e.Tier == TierLong {
			return "50_Facts"
		}
		return "50_Facts"
	}
}

func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	lastDash := false
	for _, r := range s {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if ok {
			b.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func stripWikiSyntax(s string) string {
	return wikiLinkPattern.ReplaceAllStringFunc(s, func(match string) string {
		parts := wikiLinkPattern.FindStringSubmatch(match)
		if len(parts) < 2 {
			return match
		}
		return parts[1]
	})
}

func truncateRunes(s string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen]) + "..."
}

func renderMemoryNote(e *Entry) string {
	fm := memoryNoteFrontmatter{
		Resources:     e.Resources,
		ID:            e.ID,
		Type:          "memory",
		Tier:          e.Tier.String(),
		Category:      e.Category,
		Importance:    e.Importance,
		AccessCount:   e.AccessCount,
		CreatedAt:     e.CreatedAt,
		AccessedAt:    e.AccessedAt,
		Tags:          e.Tags,
		SummaryOf:     e.SummaryOf,
		ExpiresAt:     e.ExpiresAt,
		Status:        e.Status,
		ValidFrom:     e.ValidFrom,
		ValidUntil:    e.ValidUntil,
		Links:         e.Links,
		Aliases:       e.Aliases,
		StateKey:      e.StateKey,
		StateValue:    e.StateValue,
		Confidence:    e.Confidence,
		Supersedes:    e.Supersedes,
		RoutePolicies: e.RoutePolicies,
		BlockID:       e.BlockID,
	}
	yml, _ := yaml.Marshal(fm)
	title := strings.TrimSpace(stripWikiSyntax(e.Content))
	if title == "" {
		title = e.ID
	}
	title = truncateRunes(strings.ReplaceAll(title, "\n", " "), 80)

	var b strings.Builder
	b.WriteString("---\n")
	b.Write(yml)
	b.WriteString("---\n\n")
	b.WriteString("# " + title + "\n\n")
	b.WriteString("## Memory\n\n")
	b.WriteString(strings.TrimSpace(e.Content))
	b.WriteString("\n\n^" + e.BlockID + "\n")
	if len(e.Links) > 0 || len(e.SummaryOf) > 0 {
		b.WriteString("\n## Links\n\n")
		for _, link := range e.Links {
			b.WriteString("- [[" + link + "]]\n")
		}
		for _, id := range e.SummaryOf {
			b.WriteString("- Summary source: `" + strings.TrimSpace(id) + "`\n")
		}
	}
	return b.String()
}

// decodeMemoryNote preserves missing fields until the caller has captured
// audit metadata. Call normalizeEntryForNote before using the entry.
func decodeMemoryNote(path, root string, raw []byte) (*Entry, bool, error) {
	fmRaw, body, ok := splitFrontmatter(string(raw))
	if !ok {
		return nil, false, nil
	}
	var fm memoryNoteFrontmatter
	if err := yaml.Unmarshal([]byte(fmRaw), &fm); err != nil {
		return nil, false, err
	}
	if fm.Type != "memory" || fm.ID == "" {
		return nil, false, nil
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		rel = path
	}
	// The first Memory section is the note body used for titles and search.
	// Later sections and their block ids stay attached so a wikilink can name
	// a block that is not in that first section. Only the note's own trailing
	// block id is removed; other ^id markers are locators.
	content := extractMarkdownSection(body, "Memory")
	if content == "" && !hasMarkdownSection(body, "Memory") {
		content = strings.TrimSpace(bodyWithoutTitle(body))
	}
	if rest := bodyAfterFirstMemory(body, fm.BlockID, fm.Links, fm.SummaryOf); rest != "" {
		content = strings.TrimSpace(content + "\n\n" + rest)
	}
	content = strings.TrimSpace(stripOwnBlockID(content, fm.BlockID))
	policies, err := policy.Normalize(fm.RoutePolicies)
	if err != nil {
		return nil, false, fmt.Errorf("invalid route_policies: %w", err)
	}

	refs, err := mergeResourceRefs(nil, fm.Resources)
	if err != nil {
		return nil, false, err
	}
	entry := &Entry{Resources: refs,
		ID:            fm.ID,
		Content:       content,
		Category:      fm.Category,
		Tier:          parseTier(fm.Tier),
		Importance:    fm.Importance,
		AccessCount:   fm.AccessCount,
		CreatedAt:     fm.CreatedAt,
		AccessedAt:    fm.AccessedAt,
		Tags:          fm.Tags,
		SummaryOf:     fm.SummaryOf,
		ExpiresAt:     fm.ExpiresAt,
		Status:        fm.Status,
		ValidFrom:     fm.ValidFrom,
		ValidUntil:    fm.ValidUntil,
		Links:         normalizeMemoryLinks(append(fm.Links, extractWikiLinks(content)...)),
		Aliases:       dedupSlice(fm.Aliases),
		StateKey:      fm.StateKey,
		StateValue:    fm.StateValue,
		Confidence:    fm.Confidence,
		Supersedes:    dedupSlice(fm.Supersedes),
		RoutePolicies: policies,
		BlockID:       fm.BlockID,
		Path:          filepath.ToSlash(rel),
	}
	return entry, true, nil
}

func splitFrontmatter(md string) (string, string, bool) {
	return notemd.SplitFrontmatter(md)
}

func bodyWithoutTitle(body string) string {
	return notemd.BodyWithoutTitle(body)
}

func extractMarkdownSection(body, heading string) string {
	return notemd.Section(body, heading)
}

func hasMarkdownSection(body, heading string) bool {
	target := "## " + strings.TrimSpace(heading)
	for _, line := range strings.Split(body, "\n") {
		if strings.TrimSpace(line) == target {
			return true
		}
	}
	return false
}

func parseTier(raw string) Tier {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "short", "0":
		return TierShort
	case "medium", "mid", "1", "":
		return TierMedium
	case "long", "2":
		return TierLong
	default:
		return TierMedium
	}
}

func bodyAfterFirstMemory(body, ownBlockID string, generatedLinks, generatedSources []string) string {
	generated := generatedLinkLines(generatedLinks, generatedSources)
	lines := strings.Split(body, "\n")
	start := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == "## Memory" {
			start = i + 1
			break
		}
	}
	if start < 0 {
		return ""
	}

	var sections []string
	for i := start; i < len(lines); {
		if !strings.HasPrefix(strings.TrimSpace(lines[i]), "## ") {
			i++
			continue
		}
		end := i + 1
		for end < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[end]), "## ") {
			end++
		}
		heading := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[i]), "## "))
		// Links are rendered from frontmatter on every save. Keeping those
		// generated lines in Entry.Content would make the next render feed them
		// back into the note and grow the file on every reload. Only the exact
		// lines render produces are dropped; a user's own "## Links" section
		// and links added by hand stay.
		sectionLines := lines[i+1 : end]
		isLinks := strings.EqualFold(heading, "Links")
		if isLinks {
			sectionLines = withoutGeneratedLinkLines(sectionLines, generated, ownBlockID)
		}
		sectionBody := strings.TrimSpace(strings.Join(sectionLines, "\n"))
		sectionBodyWithoutOwnBlock := strings.TrimSpace(stripOwnBlockID(sectionBody, ownBlockID))
		emptyGenerated := sectionBodyWithoutOwnBlock == "" && (isLinks || strings.EqualFold(heading, "Memory"))
		if !emptyGenerated {
			sections = append(sections, strings.TrimSpace(lines[i]+"\n"+sectionBody))
		}
		i = end
	}
	return strings.TrimSpace(strings.Join(sections, "\n\n"))
}

// generatedLinkLines returns the exact lines renderMemoryNote writes under
// "## Links" for the given frontmatter values.
func generatedLinkLines(links, sources []string) map[string]bool {
	lines := make(map[string]bool, len(links)+len(sources))
	for _, link := range links {
		lines["- [["+link+"]]"] = true
	}
	for _, id := range sources {
		lines["- Summary source: `"+strings.TrimSpace(id)+"`"] = true
	}
	return lines
}

// withoutGeneratedLinkLines drops generated link lines and the note's own
// block id markers, keeping everything else in the section.
func withoutGeneratedLinkLines(lines []string, generated map[string]bool, ownBlockID string) []string {
	ownBlockID = strings.TrimSpace(ownBlockID)
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if generated[trimmed] || (ownBlockID != "" && trimmed == "^"+ownBlockID) {
			continue
		}
		kept = append(kept, line)
	}
	return kept
}

func stripOwnBlockID(content, blockID string) string {
	blockID = strings.TrimSpace(blockID)
	if blockID == "" {
		return content
	}
	lines := strings.Split(content, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		if strings.TrimSpace(lines[i]) == "^"+blockID {
			return strings.TrimSpace(strings.Join(append(lines[:i], lines[i+1:]...), "\n"))
		}
		return content
	}
	return content
}

func extractWikiLinks(text string) []string {
	matches := wikiLinkPattern.FindAllStringSubmatch(text, -1)
	links := make([]string, 0, len(matches))
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		link := strings.TrimSpace(m[1])
		if link != "" {
			links = append(links, link)
		}
	}
	return normalizeLinks(links)
}

func normalizeLinks(links []string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, len(links))
	for _, link := range links {
		link = strings.TrimSpace(link)
		if link == "" {
			continue
		}
		key := strings.ToLower(link)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, link)
	}
	return out
}

func normalizeMemoryLinks(links []string) []string {
	normalized := normalizeLinks(links)
	out := make([]string, 0, len(normalized))
	for _, link := range normalized {
		link = canonicalMemoryLinkTarget(link)
		if link == "" {
			continue
		}
		out = append(out, link)
	}
	return normalizeLinks(out)
}

func canonicalMemoryLinkTarget(link string) string {
	link = strings.TrimSpace(link)
	if link == "" {
		return ""
	}
	// A heading or block locator names the note, not a second note whose title
	// is the whole locator. Concept materialization must not create that note.
	if parsed, ok := parseLinkLocator(link); ok {
		link = parsed.Target
	}
	if rule, ok := conceptRuleForName(link); ok {
		return rule.Concept
	}
	return link
}
