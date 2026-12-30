package memory

import (
	"slices"
	"strings"
	"unicode"
)

// expansionGroups records provenance, not the number of matched strings.
// For example, "weather" and "weather forecast" can both be supplied by
// one trigger. Merge overlapping expansions (including transitive overlap)
// so a single ambiguous word cannot manufacture a second independent topic.
func expansionGroups(query string) map[string]int {
	if len(queryClauses(query)) > 1 {
		return nil
	}
	var groups map[string]int
	for i, rule := range queryAliasRules {
		if !queryAliasRuleMatches(query, nil, rule.Triggers) {
			continue
		}
		if groups == nil {
			groups = make(map[string]int)
		}
		id := i + 1
		for _, word := range rule.Aliases {
			word = strings.ToLower(word)
			if prior := groups[word]; prior != 0 && prior != id {
				for term, group := range groups {
					if group == prior {
						groups[term] = id
					}
				}
			}
			groups[word] = id
		}
	}
	if len(strings.Fields(query)) > 1 {
		return groups
	}
	first := 0
	for _, id := range groups {
		if first != 0 && id != first {
			return groups
		}
		first = id
	}
	return nil
}

// Track only terms that actually contributed to the lexical score. Metadata
// may preserve an explicitly requested target, but a list of links alone
// cannot turn a note into a strong cross-topic match.
type conceptEvidence struct {
	query   string
	origins map[string]int
	named   bool
	matched []int
}

func (c *conceptEvidence) observe(term string) {
	if len(c.origins) == 0 {
		return
	}
	if id := c.origins[term]; id != 0 && !slices.Contains(c.matched, id) {
		c.matched = append(c.matched, id)
	}
	if !c.named && containsQueryText(c.query, term) {
		c.named = true
	}
}

type conceptScope struct {
	covered    map[int]bool
	background map[string]int
}

func (c *conceptScope) consider(entry *Entry, e activationEvidence) {
	if len(e.matched) == 0 {
		return
	}
	if e.bodyGroups >= 2 || e.bodyGroups == 1 && e.literalPhrase {
		if c.covered == nil {
			c.covered = make(map[int]bool)
		}
		for _, id := range e.matched[:e.bodyGroups] {
			c.covered[id] = true
		}
		return
	}
	if len(e.matched) == 1 && !e.full && !e.named && entry.StateKey == "" && len(entry.RoutePolicies) == 0 {
		// A note about a named concept (e.g. [[Instrument]]) supplies
		// direct evidence even when its name was translated by a rule.
		for _, link := range parseWikiLinks(entry.Content) {
			if e.origins[strings.ToLower(link.Target)] == e.matched[0] {
				return
			}
		}
		if c.background == nil {
			c.background = make(map[string]int)
		}
		c.background[entry.ID] = e.matched[0]
	}
}

func (c *conceptScope) isBackground(id string) bool { return c.covered[c.background[id]] }

// Clause boundaries are conservative. Do not use evidence in one request
// to suppress a standalone subject in another.
func queryClauses(query string) []string {
	return strings.FieldsFunc(query, func(r rune) bool { return strings.ContainsRune("?!;！？；。\n，,", r) })
}

// Restrict the association to a logistics object AND a transport event.
// A parcel can also be land and a package can be software. The vocabulary
// follows the object/event distinction in https://schema.org/ParcelDelivery
// and https://schema.org/DeliveryEvent. These are lookup-only terms.
var freightObjects = []string{"parcel", "shipment", "consignment", "freight", "cargo"}
var freightEvents = []string{"arrive", "arrival", "deliver", "delivery", "dispatch", "dispatched", "tracking", "track", "shipped", "transit", "courier", "carrier"}

func hasAnyTerm(text string, terms []string) bool {
	for _, term := range terms {
		if containsQueryText(text, term) {
			return true
		}
	}
	return false
}

// Allow only unqualified status requests. A tracking number, additional
// entity, or modifier must not be discarded to find a looser match.
func asksAboutDelivery(query string) bool {
	if !hasAnyTerm(query, freightObjects) {
		return false
	}
	for _, clause := range queryClauses(query) {
		if strings.IndexFunc(clause, unicode.IsDigit) >= 0 || !hasAnyTerm(clause, freightObjects) || !hasAnyTerm(clause, freightEvents) {
			continue
		}
		// The ordinary tokenizer drops single letters, including shipment IDs.
		// Only the English article and pronoun before another word are safe.
		words := strings.FieldsFunc(clause, func(r rune) bool { return !unicode.IsLetter(r) })
		qualified := false
		for i, w := range words {
			if len([]rune(w)) == 1 && (i == len(words)-1 || (w != "a" && w != "i")) {
				qualified = true
				break
			}
		}
		for _, term := range activationQueryTerms(clause) {
			if !slices.Contains(freightObjects, term) && !slices.Contains(freightEvents, term) {
				qualified = true
				break
			}
		}
		if !qualified {
			return true
		}
	}
	return false
}

func deliveryEvidence(content string) bool {
	text := strings.ToLower(content)
	if !hasAnyTerm(text, freightObjects) {
		return false
	}
	if hasAnyTerm(text, []string{"arrived", "delivered", "cancelled", "canceled", "return", "returned", "refused", "refund", "lost", "not", "never"}) {
		return false
	}
	for _, clause := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune(".!?;\n。！？；", r) }) {
		if hasAnyTerm(clause, freightObjects) && hasAnyTerm(clause, freightEvents) {
			return true
		}
	}
	return false
}

// A link in the author's text names a specific target. Preserve that
// evidence even if the target itself matches only an expanded concept.
// A tag, a shared backlink, or a metadata-only relation is weaker.
func (s *Store) hasInlineReference(score *ActivationScore) bool {
	for _, p := range score.Paths {
		if p.Kind != "wikilink_target" {
			continue
		}
		from := s.entries[p.FromID]
		if from == nil {
			continue
		}
		for _, link := range parseWikiLinks(from.Content) {
			if strings.EqualFold(link.Target, p.Via) {
				return true
			}
		}
	}
	return false
}
