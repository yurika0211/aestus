// Vault load, persist, directory layout, and note deletion.
package memory

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/yurika0211/aestus/internal/notemd"
)

// ErrNoteConflict means the on-disk file changed since it was read.
var ErrNoteConflict = notemd.ErrConflict

func (s *Store) load() error {
	if err := s.ensureVaultDirs(); err != nil {
		return err
	}

	s.missingStatus = make(map[string]bool)
	maxID := int64(0)
	err := filepath.Walk(s.dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil {
			return err
		}
		if info.IsDir() {
			if info.Name() == ".lh-index" || info.Name() == ".obsidian" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.ToLower(filepath.Ext(path)) != ".md" {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		entry, ok, err := decodeMemoryNote(path, s.dir, raw)
		if err != nil {
			return fmt.Errorf("parse note %s: %w", path, err)
		}
		if !ok {
			return nil
		}
		if strings.TrimSpace(entry.Status) == "" {
			s.missingStatus[entry.ID] = true
		}
		normalizeEntryForNote(entry)
		// The cap is enforced on writes only. Dropping an existing note here
		// would hide it, and saving again would create a duplicate file.
		if info.Size() > DefaultMaxSingleFileBytes {
			s.OversizedNotes = append(s.OversizedNotes, entry.Path)
			log.Printf("memory: note %s is %d bytes, over the %d byte note cap; it is loaded but will not be rewritten", entry.Path, info.Size(), DefaultMaxSingleFileBytes)
		}
		if s.entries[entry.ID] != nil {
			s.duplicates[entry.ID] = true
		}
		s.revisions[entry.ID] = notemd.Digest(raw)
		s.entries[entry.ID] = entry
		s.paths[entry.ID] = entry.Path

		var idNum int64
		fmt.Sscanf(entry.ID, "mem_%d_%d", new(int64), &idNum)
		if idNum > maxID {
			maxID = idNum
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.nextID = maxID
	s.rebuildGraphLocked()
	return nil
}

// stageLocked remembers the pre-edit value until that file commits. New
// entries are staged before insertion. Only the owning writer holds s.mu.
func (s *Store) stageLocked(id string) {
	if _, ok := s.before[id]; ok {
		return
	}
	e := s.entries[id]
	if e == nil {
		s.before[id] = nil
		return
	}
	prev := *e
	s.before[id] = &prev
	// Readers can still hold value snapshots with these backing arrays.
	e.Tags = slices.Clone(e.Tags)
	e.Aliases = slices.Clone(e.Aliases)
	e.Links = slices.Clone(e.Links)
	e.Supersedes = slices.Clone(e.Supersedes)
	e.RoutePolicies = slices.Clone(e.RoutePolicies)
}

func (s *Store) rollbackLocked() {
	for id, prev := range s.before {
		if prev == nil {
			delete(s.entries, id)
		} else {
			s.entries[id] = prev
		}
	}
	clear(s.before)
}

func (s *Store) checkUniqueLocked(id string) error {
	if s.duplicates[id] {
		return fmt.Errorf("duplicate memory ID %s: resolve duplicate notes before writing", id)
	}
	return nil
}

// persist commits one note at a time. Publish replacement state before
// superseding history. On failure, committed files stay visible and only
// uncommitted edits roll back, including any auto-created concept entries.
func (s *Store) persist(primary ...string) error {
	defer s.rollbackLocked()
	ids := sortedMemoryEntryIDs(s.before)
	if len(primary) > 0 {
		if i := slices.Index(ids, primary[0]); i > 0 {
			ids[0], ids[i] = ids[i], ids[0]
		}
	}
	for _, id := range ids {
		if err := s.checkUniqueLocked(id); err != nil {
			return err
		}
	}
	for _, id := range ids {
		e := s.entries[id]
		normalizeEntryForNote(e)
		if e.Path == "" {
			e.Path = s.uniqueNotePathForEntry(e, nil, "")
		}
		body := []byte(renderMemoryNote(e))
		if int64(len(body)) > s.maxSingleFileBytes() {
			return s.noteTooLargeError(len(body))
		}
		path := filepath.Join(s.dir, e.Path)
		rev := notemd.Digest(body)
		if rev != s.revisions[id] {
			if err := s.revisions[id].Write(path, body); err != nil {
				return fmt.Errorf("write memory note %s: %w", path, err)
			}
		} else if err := rev.Check(path); err != nil {
			return err
		}
		s.graph.update(s.before[id], e)
		s.revisions[id] = rev
		s.paths[id] = e.Path
		delete(s.before, id)
		delete(s.accessDirty, id)
		delete(s.missingStatus, id)
	}
	return nil
}

// FlushAccessStats checkpoints only recalled notes. A normal write of the
// same ID also checkpoints its counters. Pending counters are best effort
// across crashes and remain pending on write failure.
func (s *Store) FlushAccessStats() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for id := range s.accessDirty {
		s.stageLocked(id)
	}
	return s.persist()
}

func (s *Store) noteTooLargeError(size int) error {
	return fmt.Errorf("%w: the note would be %d bytes but the limit is %d bytes; shorten the content or split it into several notes",
		ErrNoteTooLarge, size, s.maxSingleFileBytes())
}

// checkNoteSize reports ErrNoteTooLarge when e would render over the cap.
func (s *Store) checkNoteSize(e *Entry) error {
	if size := len(renderMemoryNote(e)); int64(size) > s.maxSingleFileBytes() {
		return s.noteTooLargeError(size)
	}
	return nil
}

// checkNoteGrowthLocked is checkNoteSize for an update of an existing note.
// A note that is already over the cap may be touched as long as it does not
// get larger.
func (s *Store) checkNoteGrowthLocked(e, prev *Entry) error {
	size := len(renderMemoryNote(e))
	if int64(size) <= s.maxSingleFileBytes() || size <= len(renderMemoryNote(prev)) {
		return nil
	}
	return s.noteTooLargeError(size)
}

func (s *Store) maxSingleFileBytes() int64 {
	if s == nil || s.MaxSingleFileBytes <= 0 {
		return DefaultMaxSingleFileBytes
	}
	return s.MaxSingleFileBytes
}

func sortedMemoryEntryIDs(entries map[string]*Entry) []string {
	ids := make([]string, 0, len(entries))
	for id := range entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func (s *Store) ensureVaultDirs() error {
	dirs := []string{
		"00_Index",
		"10_Profile",
		"20_Projects",
		"30_Sessions",
		"40_Decisions",
		"50_Facts",
		"60_Rules",
		"70_Concepts",
		"70_Trajectories",
		"90_Archive",
		".lh-index",
	}
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return fmt.Errorf("create memory vault: %w", err)
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(filepath.Join(s.dir, dir), 0700); err != nil {
			return fmt.Errorf("create memory vault dir %s: %w", dir, err)
		}
	}
	if err := s.ensureVaultReadme(); err != nil {
		return err
	}
	return nil
}

func (s *Store) ensureVaultReadme() error {
	path := filepath.Join(s.dir, "00_Index", "Aestus Memory Vault.md")
	if st, err := os.Stat(path); err == nil && !st.IsDir() {
		return nil
	}
	// Keep an existing LuckyAgent index note intact when opening a vault
	// created by the source project. New vaults receive an Aestus-branded index.
	legacyPath := filepath.Join(s.dir, "00_Index", "LuckyAgent Memory Vault.md")
	if st, err := os.Stat(legacyPath); err == nil && !st.IsDir() {
		return nil
	}
	body := strings.TrimSpace(`# Aestus Memory Vault

This directory is the Aestus durable memory source of truth.

- Memory notes are Obsidian-compatible Markdown files under the category folders.
- Authoritative memory notes use YAML frontmatter with type: memory.
- Wikilinks, tags, aliases, temporal state fields, typed route policies, and block IDs are part of the memory graph.
- The RAG SQLite database is for indexed documents, not durable user memory.
- An external Obsidian app vault, .obsidian directory, or OBSIDIAN_VAULT_PATH is not required for Aestus memory.
`) + "\n"
	if err := (notemd.Revision{}).Write(path, []byte(body)); err != nil {
		return fmt.Errorf("write memory vault readme: %w", err)
	}
	return nil
}

func (s *Store) removeEntryLocked(id string) error {
	if err := s.checkUniqueLocked(id); err != nil {
		return err
	}
	path := filepath.Join(s.dir, s.paths[id])
	if err := s.revisions[id].Check(path); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	s.graph.update(s.entries[id], nil)
	delete(s.entries, id)
	delete(s.paths, id)
	delete(s.revisions, id)
	delete(s.accessDirty, id)
	delete(s.missingStatus, id)
	return nil
}

func (s *Store) removeEntriesLocked(ids []string) int {
	removed := 0
	for _, id := range ids {
		if err := s.removeEntryLocked(id); err == nil {
			removed++
		} else {
			log.Printf("memory: remove %s: %v", id, err)
		}
	}
	return removed
}

// A path-only move preserves the exact original bytes, including external
// formatting. Subsequent content edits commit against the new path.
func (s *Store) moveLocked(e *Entry, rel string) error {
	if e.Path == rel {
		return nil
	}
	if err := s.checkUniqueLocked(e.ID); err != nil {
		return err
	}
	from, to := filepath.Join(s.dir, e.Path), filepath.Join(s.dir, rel)
	if err := s.revisions[e.ID].Check(from); err != nil {
		return err
	}
	if err := (notemd.Revision{}).Check(to); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0700); err != nil {
		return err
	}
	if err := os.Rename(from, to); err != nil {
		return err
	}
	prev := *e
	e.Path = rel
	s.paths[e.ID] = rel
	s.graph.update(&prev, e)
	return nil
}
