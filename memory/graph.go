// In-memory wikilink graph rebuilt from notes. Notes stay the source of truth.
package memory

import (
	"path/filepath"
	"slices"
	"strings"
)

func newGraphIndex() *GraphIndex {
	return &GraphIndex{
		Forward:   make(map[string][]string),
		Backlinks: make(map[string][]string),
		Tags:      make(map[string][]string),
		Names:     make(map[string][]string),
	}
}

func graphKey(raw string) string {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimSuffix(raw, ".md")
	raw = strings.ReplaceAll(raw, "\\", "/")
	raw = strings.Trim(raw, "/")
	return strings.ToLower(raw)
}

func graphKeysForLink(link string) []string {
	link = strings.TrimSpace(link)
	if link == "" {
		return nil
	}
	keys := []string{graphKey(link)}
	base := strings.TrimSuffix(filepath.Base(strings.ReplaceAll(link, "\\", "/")), ".md")
	if base != "" {
		keys = append(keys, graphKey(base))
	}
	return dedupSlice(keys)
}

func graphAliasesForEntry(e *Entry) []string {
	if e == nil {
		return nil
	}
	aliases := []string{e.ID, e.BlockID}
	aliases = append(aliases, e.Aliases...)
	if e.Path != "" {
		pathNoExt := strings.TrimSuffix(filepath.ToSlash(e.Path), ".md")
		aliases = append(aliases, pathNoExt, filepath.Base(pathNoExt))
	}
	return dedupSlice(aliases)
}

func (s *Store) rebuildGraphLocked() {
	graph := newGraphIndex()
	for _, id := range sortedMemoryEntryIDs(s.entries) {
		graph.index(s.entries[id], true)
	}
	s.graph = graph
}

// Keep posting lists in ID order so the result is independent of change
// history. Distinct links can contribute the same basename.
func posting(index map[string][]string, key, id string, add bool) {
	ids := index[key]
	pos, found := slices.BinarySearch(ids, id)
	if add {
		index[key] = slices.Insert(ids, pos, id)
	} else if found {
		ids = slices.Delete(ids, pos, pos+1)
		if len(ids) == 0 {
			delete(index, key)
		} else {
			index[key] = ids
		}
	}
}

func (g *GraphIndex) index(e *Entry, add bool) {
	if e == nil {
		return
	}
	id := e.ID
	links := g.Forward[id]
	if add {
		links = normalizeMemoryLinks(append(slices.Clone(e.Links), extractWikiLinks(e.Content)...))
		g.Forward[id] = links
	} else {
		delete(g.Forward, id)
	}
	for _, link := range links {
		for _, key := range graphKeysForLink(link) {
			posting(g.Backlinks, key, id, add)
		}
	}
	for _, alias := range graphAliasesForEntry(e) {
		if key := graphKey(alias); key != "" {
			posting(g.Names, key, id, add)
		}
	}
	for _, tag := range e.Tags {
		if key := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(tag)), "#"); key != "" {
			posting(g.Tags, key, id, add)
		}
	}
}

func (g *GraphIndex) update(old, next *Entry) {
	if old != nil && next != nil && old.Path == next.Path && old.Content == next.Content &&
		old.BlockID == next.BlockID && slices.Equal(old.Tags, next.Tags) &&
		slices.Equal(old.Links, next.Links) && slices.Equal(old.Aliases, next.Aliases) {
		return
	}
	g.index(old, false)
	g.index(next, true)
}
