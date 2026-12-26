package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Seed directly so setup is linear on both sides of the persistence change.
// Use -benchtime=1x for a single real promotion per vault. Count files from
// their reset mtimes and sizes, outside the measured interval.
func BenchmarkVaultPersistence(b *testing.B) {
	for _, n := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			dir := b.TempDir()
			if _, err := NewStore(dir); err != nil {
				b.Fatal(err)
			}
			fixed := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
			for i := 0; i < n; i++ {
				e := &Entry{ID: fmt.Sprintf("mem_1_%d", i), Content: fmt.Sprintf("fixture %05d [[node%d]]", i, i%101), Category: "fact", Tags: []string{"sample"}, Tier: TierMedium, Importance: 0.5, CreatedAt: fixed}
				normalizeEntryForNote(e)
				if err := os.WriteFile(filepath.Join(dir, "50_Facts", e.ID+".md"), []byte(renderMemoryNote(e)), 0600); err != nil {
					b.Fatal(err)
				}
			}
			var s *Store
			b.Run("Open", func(b *testing.B) {
				for i := 0; i < b.N; i++ {
					var err error
					s, err = NewStore(dir)
					if err != nil || s.Count() != n {
						b.Fatalf("open: %v", err)
					}
				}
			})
			if s == nil {
				var err error
				s, err = NewStore(dir)
				if err != nil {
					b.Fatal(err)
				}
			}
			b.Run("Rebuild", func(b *testing.B) {
				for i := 0; i < b.N; i++ {
					s.rebuildGraphLocked()
				}
			})
			b.Run("Promote", func(b *testing.B) {
				b.StopTimer()
				var files, bytes int64
				for i := 0; i < b.N; i++ {
					for _, rel := range s.paths {
						if err := os.Chtimes(filepath.Join(dir, rel), fixed, fixed); err != nil {
							b.Fatal(err)
						}
					}
					s.entries["mem_1_0"].Tier = TierMedium
					b.StartTimer()
					err := s.Promote("mem_1_0")
					b.StopTimer()
					if err != nil {
						b.Fatal(err)
					}
					for _, rel := range s.paths {
						st, err := os.Stat(filepath.Join(dir, rel))
						if err != nil {
							b.Fatal(err)
						}
						if !st.ModTime().Equal(fixed) {
							files++
							bytes += st.Size()
						}
					}
				}
				b.ReportMetric(float64(files)/float64(b.N), "files/op")
				b.ReportMetric(float64(bytes)/float64(b.N), "note-B/op")
			})
		})
	}
}
