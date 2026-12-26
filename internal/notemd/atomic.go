package notemd

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Revision is derived from the bytes read, including unrecognized YAML and
// hand-written sections. The zero value means the path must be unused.
type Revision [sha256.Size]byte

func Digest(raw []byte) Revision { return sha256.Sum256(raw) }

var ErrConflict = errors.New("note changed externally; reopen the vault before writing")

// Check detects stale writers, including same-size edits with unchanged mtime.
// The vault still requires one writer. This is not a filesystem lock.
func (r Revision) Check(path string) error {
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		if r == (Revision{}) {
			return nil
		}
		return fmt.Errorf("%s: %w", path, ErrConflict)
	}
	if err != nil {
		return err
	}
	if r == (Revision{}) || !st.Mode().IsRegular() {
		return fmt.Errorf("%s: %w", path, ErrConflict)
	}
	if st.Mode().Perm()&0200 == 0 {
		return fmt.Errorf("%s: %w", path, os.ErrPermission)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if Digest(raw) != r {
		return fmt.Errorf("%s: %w", path, ErrConflict)
	}
	return nil
}

// Write publishes one complete, synced file. A crash can strand a non-Markdown
// temp. There is no directory fsync or transaction spanning multiple notes.
func (r Revision) Write(path string, body []byte) error {
	return r.write(path, body, os.Rename)
}

func (r Revision) write(path string, body []byte, replace func(string, string) error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".aestus-*.tmp")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	_, err = f.Write(body)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = r.Check(path); err != nil {
		return err
	}
	return replace(name, path)
}
