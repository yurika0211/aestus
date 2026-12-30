package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMemoryNoteRoundTripDoesNotDuplicateLinksSection(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	result, err := store.SaveWithOptionsResult("A durable fact.", "knowledge", TierLong, 0.9, SaveOptions{Links: []string{"RAG"}})
	if err != nil {
		t.Fatalf("save linked memory: %v", err)
	}
	notePath := filepath.Join(dir, filepath.FromSlash(result.Path))

	for i := 0; i < 3; i++ {
		store, err = NewStore(dir)
		if err != nil {
			t.Fatalf("reload %d: %v", i, err)
		}
		entry, err := store.Get(result.ID)
		if err != nil {
			t.Fatalf("get linked memory after reload %d: %v", i, err)
		}
		if strings.Contains(entry.Content, "## Links") {
			t.Fatalf("generated links section became durable content on reload %d: %q", i, entry.Content)
		}
		if _, err := store.SaveWithOptionsResult("Unrelated fact.", "knowledge", TierLong, 0.4, SaveOptions{}); err != nil {
			t.Fatalf("save unrelated memory %d: %v", i, err)
		}
		raw, err := os.ReadFile(notePath)
		if err != nil {
			t.Fatalf("read note after save %d: %v", i, err)
		}
		if got := strings.Count(string(raw), "\n## Links\n"); got != 1 {
			t.Fatalf("links section count after save %d = %d, want 1", i, got)
		}
	}
}

func TestMemoryNoteLoadDropsRepeatedGeneratedSections(t *testing.T) {
	dir := t.TempDir()
	noteDir := filepath.Join(dir, "50_Facts")
	if err := os.MkdirAll(noteDir, 0o700); err != nil {
		t.Fatalf("mkdir note dir: %v", err)
	}
	raw := `---
id: mem_1
type: memory
tier: long
category: knowledge
importance: 0.9
created_at: 2026-10-31T00:00:00Z
accessed_at: 2026-10-31T00:00:00Z
links:
  - RAG
block_id: mem-1
---

# ## Memory ## Memory ## Memory

## Memory

## Memory

## Memory

^mem-1

## Links

- [[RAG]]

^mem-1
`
	path := filepath.Join(noteDir, "Memory.md")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatalf("write note: %v", err)
	}

	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	entry, err := store.Get("mem_1")
	if err != nil {
		t.Fatalf("get note: %v", err)
	}
	if strings.Contains(entry.Content, "## Links") || strings.Contains(entry.Content, "## Memory") {
		t.Fatalf("generated sections retained as memory content: %q", entry.Content)
	}
	if len(entry.Links) != 1 || entry.Links[0] != "RAG" {
		t.Fatalf("frontmatter link was not preserved: %#v", entry.Links)
	}
}

// Exercise the renderer with a real edit of the fixture note. Saving an
// unrelated note no longer rewrites every file in the vault.
func reloadAndSave(t *testing.T, dir string, i int) *Store {
	t.Helper()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("reload %d: %v", i, err)
	}
	for id, e := range store.entries {
		if e.Category == "knowledge" {
			store.stageLocked(id)
			e.AccessCount++
		}
	}
	if err := store.persist(); err != nil {
		t.Fatalf("rewrite %d: %v", i, err)
	}
	return store
}

func TestMemoryNoteKeepsUserAuthoredLinksSection(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	result, err := store.SaveWithOptionsResult("A durable fact.", "knowledge", TierLong, 0.9, SaveOptions{Links: []string{"RAG"}})
	if err != nil {
		t.Fatalf("save linked memory: %v", err)
	}
	notePath := filepath.Join(dir, filepath.FromSlash(result.Path))

	// Simulate a user editing the note in Obsidian: a section of their own
	// named "## Links" plus a link added by hand to the generated list.
	raw, err := os.ReadFile(notePath)
	if err != nil {
		t.Fatalf("read note: %v", err)
	}
	edited := string(raw) + "- [[HandAdded]]\n\n## Links\n\n- https://example.com/user-url\n- see [[OtherNote]] for context\n"
	if err := os.WriteFile(notePath, []byte(edited), 0o600); err != nil {
		t.Fatalf("write edited note: %v", err)
	}

	var sizes []int
	for i := 0; i < 4; i++ {
		store = reloadAndSave(t, dir, i)
		got, err := os.ReadFile(notePath)
		if err != nil {
			t.Fatalf("read note after save %d: %v", i, err)
		}
		sizes = append(sizes, len(got))
		for _, want := range []string{"https://example.com/user-url", "[[OtherNote]]", "[[HandAdded]]", "[[RAG]]"} {
			if !strings.Contains(string(got), want) {
				t.Fatalf("save %d lost %q:\n%s", i, want, got)
			}
		}
		if n := strings.Count(string(got), "\n- https://example.com/user-url\n"); n != 1 {
			t.Fatalf("save %d: user URL appears %d times, want 1:\n%s", i, n, got)
		}
		// Once the link is in frontmatter it is written back only by the
		// generated list, so it must not be duplicated either.
		if i > 0 {
			if n := strings.Count(string(got), "- [[HandAdded]]"); n != 1 {
				t.Fatalf("save %d: hand-added link appears %d times, want 1:\n%s", i, n, got)
			}
		}
	}
	for i := 2; i < len(sizes); i++ {
		if sizes[i] != sizes[i-1] {
			t.Fatalf("note size not stable across saves: %v", sizes)
		}
	}
	entry, err := store.Get(result.ID)
	if err != nil {
		t.Fatalf("get note: %v", err)
	}
	links := strings.Join(entry.Links, ",")
	for _, want := range []string{"RAG", "HandAdded", "OtherNote"} {
		if !strings.Contains(links, want) {
			t.Fatalf("entry links %v missing %q", entry.Links, want)
		}
	}
}

func TestMemoryNoteKeepsHandAddedLinkInMemoryBody(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	result, err := store.SaveWithOptionsResult("A durable fact.", "knowledge", TierLong, 0.9, SaveOptions{Links: []string{"RAG"}})
	if err != nil {
		t.Fatalf("save linked memory: %v", err)
	}
	notePath := filepath.Join(dir, filepath.FromSlash(result.Path))
	raw, err := os.ReadFile(notePath)
	if err != nil {
		t.Fatalf("read note: %v", err)
	}
	edited := strings.Replace(string(raw), "## Memory\n\nA durable fact.", "## Memory\n\nA durable fact, related to [[Hand Link]].", 1)
	if err := os.WriteFile(notePath, []byte(edited), 0o600); err != nil {
		t.Fatalf("write edited note: %v", err)
	}
	for i := 0; i < 3; i++ {
		store = reloadAndSave(t, dir, i)
	}
	entry, err := store.Get(result.ID)
	if err != nil {
		t.Fatalf("get note: %v", err)
	}
	if !strings.Contains(entry.Content, "[[Hand Link]]") {
		t.Fatalf("hand-added link lost from content: %q", entry.Content)
	}
	got, _ := os.ReadFile(notePath)
	if !strings.Contains(string(got), "- [[Hand Link]]") {
		t.Fatalf("hand-added link missing from generated list:\n%s", got)
	}
}

func TestMemoryNoteGrownFileShrinksAndKeepsUserLinks(t *testing.T) {
	dir := t.TempDir()
	noteDir := filepath.Join(dir, "50_Facts")
	if err := os.MkdirAll(noteDir, 0o700); err != nil {
		t.Fatalf("mkdir note dir: %v", err)
	}
	// A note that already grew under the old behaviour (generated Links
	// sections nested in Memory and repeated), plus one genuine user section.
	raw := `---
id: mem_1
type: memory
tier: long
category: knowledge
importance: 0.9
created_at: 2026-10-31T00:00:00Z
accessed_at: 2026-10-31T00:00:00Z
links:
  - RAG
block_id: mem-1
---

# A durable fact.

## Memory

A durable fact.

## Links

- [[RAG]]

^mem-1

^mem-1

## Links

- [[RAG]]

^mem-1

## Links

- [[RAG]]

^mem-1

## Links

- https://example.com/keep-me

^mem-1
`
	path := filepath.Join(noteDir, "Memory.md")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatalf("write note: %v", err)
	}
	for i := 0; i < 3; i++ {
		reloadAndSave(t, dir, i)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read note: %v", err)
	}
	// Memory + the user's section + the one generated section, nothing more.
	if n := strings.Count(string(got), "\n## Links\n"); n != 2 {
		t.Fatalf("links section count = %d, want 2 (user + generated):\n%s", n, got)
	}
	if n := strings.Count(string(got), "\n## Memory\n"); n != 1 {
		t.Fatalf("memory section count = %d, want 1:\n%s", n, got)
	}
	if n := strings.Count(string(got), "^mem-1"); n > 3 {
		t.Fatalf("block id repeated %d times, want at most 3:\n%s", n, got)
	}
	if n := strings.Count(string(got), "- [[RAG]]"); n != 1 {
		t.Fatalf("generated link appears %d times, want 1:\n%s", n, got)
	}
	if n := strings.Count(string(got), "\n- https://example.com/keep-me\n"); n != 1 {
		t.Fatalf("user URL appears %d times, want 1:\n%s", n, got)
	}
}
