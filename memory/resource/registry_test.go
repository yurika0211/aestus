package resource

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRegistryIdentityAndIntegrity(t *testing.T) {
	dir := t.TempDir()
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	permit := func(Ref, Level) bool { return true }
	ref := Ref{"asset", "1"}
	importText := func(id Ref, body string) (Metadata, error) {
		return r.Import(id, "copy.txt", "text/plain", strings.NewReader(body), 16)
	}
	m, err := importText(ref, "abcdefgh")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := importText(ref, "different"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err := importText(Ref{"asset", "2"}, "different"); err != nil {
		t.Fatal(err)
	}
	if _, err := importText(ref, strings.Repeat("x", 17)); !errors.Is(err, ErrBudget) {
		t.Fatal(err)
	}
	dup, err := importText(Ref{"other", "1"}, "abcdefgh")
	if err != nil || dup.URI != m.URI {
		t.Fatal("not deduplicated", err)
	}
	if files, err := os.ReadDir(filepath.Join(dir, "objects")); err != nil || len(files) != 2 {
		t.Fatal("objects", files, err)
	}
	if _, err := r.Import(ref, "../escape.txt", "text/plain", strings.NewReader(""), 10); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := r.Metadata(ref, nil); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	if _, err := r.ReadOriginal(ref, permit, 0, 4, 3); !errors.Is(err, ErrBudget) {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	r, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	data, err := r.ReadOriginal(ref, permit, 2, 3, 3)
	if err != nil || string(data) != "cde" {
		t.Fatal(string(data), err)
	}
	path := filepath.Join(dir, m.URI)
	if err := os.WriteFile(path, []byte("abcdefgX"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadOriginal(ref, permit, 2, 3, 3); !errors.Is(err, ErrConflict) {
		t.Fatal("accepted corrupt original", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Metadata(ref, permit); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err := importText(ref, "abcdefgh"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadOriginal(ref, permit, 2, 3, 3); err != nil {
		t.Fatal(err)
	}
}

func TestRegistryEvidenceValidationAndScope(t *testing.T) {
	r, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	m, err := r.Import(Ref{"slide", "1"}, "deck.pdf", "application/pdf", strings.NewReader("fixture"), 20)
	if err != nil {
		t.Fatal(err)
	}
	allow := func(ref Ref, l Level) bool { return ref == m.Ref && l != Original }
	evidence := Evidence{Source: "synthetic", GeneratorVersion: "v1", At: time.Now(), Location: Locator{Page: 4, Region: &[4]float64{.1, .1, .5, .5}}}
	a := Annotations{Ref: m.Ref, SHA256: m.SHA256, Fragments: []Fragment{{"ocr", "blue", evidence}}, Edges: []Edge{{Ref{"hidden", "1"}, "suggests", "semantic", evidence}}}
	if err := r.Annotate(a); err != nil {
		t.Fatal(err)
	}
	got, err := r.Describe(m.Ref, allow)
	if err != nil || len(got.Edges) != 0 || got.Fragments[0].Location.Page != 4 {
		t.Fatal(got, err)
	}
	if _, err := r.ReadOriginal(m.Ref, allow, 0, 1, 1); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	if _, _, err := r.DescribeBounded(m.Ref, allow, 1); !errors.Is(err, ErrBudget) {
		t.Fatal(err)
	}
	a.Fragments[0].Location = Locator{StartMS: 30, EndMS: 10}
	if err := r.Annotate(a); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	a.Fragments[0].Location = Locator{StartMS: 10, EndMS: 30}
	a.Fragments[0].Kind = "subtitle"
	if err := r.Annotate(a); err != nil {
		t.Fatal(err)
	}
	a.SHA256 = "wrong"
	if err := r.Annotate(a); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
}

func TestConcurrentImport(t *testing.T) {
	r, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Go(func() {
			if _, err := r.Import(Ref{"repeat", "1"}, "file.png", "image/png", strings.NewReader("sample"), 10); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
}
