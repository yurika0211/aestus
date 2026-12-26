package notemd

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestFailedReplaceLeavesOriginal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "source.md")
	original := []byte("old")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	injected := errors.New("failure before rename")
	err := Digest(original).write(path, []byte("new"), func(tmp, dest string) error {
		if filepath.Dir(tmp) != dir || dest != path {
			t.Fatal("wrong destination")
		}
		if raw, err := os.ReadFile(tmp); err != nil || string(raw) != "new" {
			t.Fatalf("incomplete temp: %q %v", raw, err)
		}
		if st, err := os.Stat(tmp); err != nil || runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0 {
			t.Fatalf("unsafe temp: %v %v", st, err)
		}
		return injected
	})
	if !errors.Is(err, injected) {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != "old" {
		t.Fatalf("lost original: %q %v", raw, err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
		t.Fatalf("temp leaked: %v %v", files, err)
	}
}
