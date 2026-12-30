// Package resource stores immutable originals and independently readable
// descriptions. A trusted host owns import, annotation and authorization.
package resource

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Ref struct {
	ID      string `json:"id" yaml:"id"`
	Version string `json:"version" yaml:"version"`
}

func (r Ref) Valid() bool {
	return r.ID != "" && r.Version != "" && len(r.ID) <= 256 && len(r.Version) <= 128 && strings.TrimSpace(r.ID) == r.ID && strings.TrimSpace(r.Version) == r.Version && !strings.ContainsAny(r.ID+r.Version, "\x00\r\n")
}

func (r Ref) key() string { return fmt.Sprintf("%x", sha256.Sum256([]byte(r.ID+"\x00"+r.Version))) }

type Level uint8

const (
	MetadataOnly Level = iota
	Description
	Original
)

// Permit must check the trusted caller's scope for each immutable version.
// Nil denies all reads. Import and annotation belong to the trusted writer.
type Permit func(Ref, Level) bool

type Metadata struct {
	Ref      Ref
	Filename string
	MIME     string
	Bytes    int64
	SHA256   string
	URI      string
}

// Region is a normalized x,y,width,height rectangle. Pages are one-based.
// StartMS and EndMS describe a half-open time interval.
type Locator struct {
	Page    int         `json:",omitempty"`
	StartMS int64       `json:",omitempty"`
	EndMS   int64       `json:",omitempty"`
	Region  *[4]float64 `json:",omitempty"`
}

type Evidence struct {
	Source           string
	GeneratorVersion string
	At               time.Time
	Confidence       *float64 `json:",omitempty"`
	Location         Locator
}

type Fragment struct {
	Kind string // summary, ocr, subtitle or transcript
	Text string
	Evidence
}

type Edge struct {
	Target   Ref
	Relation string
	Kind     string // deterministic or semantic
	Evidence
}

type Annotations struct {
	Ref       Ref
	SHA256    string
	Fragments []Fragment
	Edges     []Edge
}

var (
	ErrDenied   = errors.New("resource access denied")
	ErrConflict = errors.New("resource identity or version conflict")
	ErrBudget   = errors.New("resource budget exceeded")
	ErrInvalid  = errors.New("invalid resource record")
)

type Registry struct {
	mu   sync.Mutex
	root *os.Root
}

func Open(dir string) (*Registry, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	for _, sub := range []string{"objects", "metadata", "annotations"} {
		if err := root.MkdirAll(sub, 0700); err != nil {
			root.Close()
			return nil, err
		}
	}
	return &Registry{root: root}, nil
}

func (r *Registry) Close() error { return r.root.Close() }

const maxAnnotationBytes = 8 << 20

func (r *Registry) stage(dir string, src io.Reader, limit int64) (string, int64, string, error) {
	name := dir + "/." + rand.Text() + ".tmp"
	f, err := r.root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", 0, "", err
	}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, hash), io.LimitReader(src, limit+1))
	if n > limit {
		err = ErrBudget
	}
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		r.root.Remove(name)
		return "", 0, "", err
	}
	return name, n, hex.EncodeToString(hash.Sum(nil)), nil
}

func (r *Registry) publish(dir string, ref Ref, v any, limit int64) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if int64(len(raw)) > limit {
		return ErrBudget
	}
	tmp, _, _, err := r.stage(dir, bytes.NewReader(raw), limit)
	if err != nil {
		return err
	}
	defer r.root.Remove(tmp)
	return r.root.Rename(tmp, dir+"/"+ref.key()+".json")
}

func (r *Registry) load(dir string, ref Ref, v any, limit int64) error {
	if !ref.Valid() {
		return ErrInvalid
	}
	path := dir + "/" + ref.key() + ".json"
	f, err := r.root.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return err
	}
	if int64(len(raw)) > limit {
		return ErrBudget
	}
	return json.Unmarshal(raw, v)
}

// Import streams a bounded local reader. Metadata is published last. A crash
// may leave an unreferenced object, which is safe to reuse on the next import.
func (r *Registry) Import(ref Ref, name, mediaType string, src io.Reader, limit int64) (Metadata, error) {
	var zero Metadata
	if !ref.Valid() || src == nil || name == "" || name == "." || name == ".." || filepath.Base(name) != name || strings.ContainsAny(name, "/\\\x00\r\n") || limit <= 0 || limit == math.MaxInt64 {
		return zero, ErrInvalid
	}
	if _, _, err := mime.ParseMediaType(mediaType); err != nil {
		return zero, ErrInvalid
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	tmp, size, sum, err := r.stage("objects", src, limit)
	if err != nil {
		return zero, err
	}
	defer r.root.Remove(tmp)
	meta := Metadata{ref, name, mediaType, size, sum, "objects/" + sum}
	var old Metadata
	err = r.load("metadata", ref, &old, 64<<10)
	exists := err == nil
	if exists && old != meta {
		return zero, ErrConflict
	}
	if err != nil && !os.IsNotExist(err) {
		return zero, err
	}
	if st, err := r.root.Lstat(meta.URI); os.IsNotExist(err) {
		if err = r.root.Rename(tmp, meta.URI); err != nil {
			return zero, err
		}
	} else if err != nil {
		return zero, err
	} else if !st.Mode().IsRegular() || st.Size() != size {
		return zero, ErrConflict
	} else if _, err = r.readRange(meta, 0, 0); err != nil {
		return zero, err
	}
	if !exists {
		if err := r.publish("metadata", ref, meta, 64<<10); err != nil {
			return zero, err
		}
	}
	return meta, nil
}

func (r *Registry) metadata(ref Ref) (Metadata, error) {
	var m Metadata
	if err := r.load("metadata", ref, &m, 64<<10); err != nil {
		return Metadata{}, err
	}
	digest, err := hex.DecodeString(m.SHA256)
	if err != nil || len(digest) != sha256.Size || m.Ref != ref || m.URI != "objects/"+m.SHA256 || m.Bytes < 0 {
		return Metadata{}, ErrConflict
	}
	st, err := r.root.Lstat(m.URI)
	if err != nil {
		return Metadata{}, err
	}
	if !st.Mode().IsRegular() || st.Size() != m.Bytes {
		return Metadata{}, ErrConflict
	}
	return m, nil
}

func (r *Registry) Metadata(ref Ref, allow Permit) (Metadata, error) {
	if allow == nil || !allow(ref, MetadataOnly) {
		return Metadata{}, ErrDenied
	}
	return r.metadata(ref)
}

func (e Evidence) valid() bool {
	if strings.TrimSpace(e.Source) == "" || strings.TrimSpace(e.GeneratorVersion) == "" || e.At.IsZero() {
		return false
	}
	if c := e.Confidence; c != nil && (*c < 0 || *c > 1 || math.IsNaN(*c)) {
		return false
	}
	l := e.Location
	if l.Page < 0 || l.StartMS < 0 || l.EndMS < 0 || (l.StartMS != 0 || l.EndMS != 0) && l.EndMS <= l.StartMS {
		return false
	}
	if a := l.Region; a != nil && (a[0] < 0 || a[1] < 0 || a[2] <= 0 || a[3] <= 0 || a[0]+a[2] > 1 || a[1]+a[3] > 1) {
		return false
	}
	return true
}

func (a Annotations) validate(m Metadata) error {
	if a.Ref != m.Ref || a.SHA256 != m.SHA256 {
		return ErrConflict
	}
	for _, f := range a.Fragments {
		switch f.Kind {
		case "summary", "ocr", "subtitle", "transcript":
		default:
			return ErrInvalid
		}
		if !f.valid() || strings.TrimSpace(f.Text) == "" {
			return ErrInvalid
		}
	}
	for _, e := range a.Edges {
		if !e.Target.Valid() || !e.valid() || strings.TrimSpace(e.Relation) == "" || e.Kind != "semantic" && e.Kind != "deterministic" {
			return ErrInvalid
		}
	}
	return nil
}

func (r *Registry) Annotate(a Annotations) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, err := r.metadata(a.Ref)
	if err != nil {
		return err
	}
	if err := a.validate(m); err != nil {
		return err
	}
	return r.publish("annotations", a.Ref, a, maxAnnotationBytes)
}

func (r *Registry) Describe(ref Ref, allow Permit) (Annotations, error) {
	if allow == nil || !allow(ref, MetadataOnly) || !allow(ref, Description) {
		return Annotations{}, ErrDenied
	}
	return r.describe(ref, allow, maxAnnotationBytes)
}

// DescribeBounded charges the encoded annotation size to the caller's
// aggregate budget. Oversized records are skipped before decoding.
func (r *Registry) DescribeBounded(ref Ref, allow Permit, budget int64) (Annotations, int64, error) {
	if allow == nil || !allow(ref, MetadataOnly) || !allow(ref, Description) {
		return Annotations{}, 0, ErrDenied
	}
	if !ref.Valid() {
		return Annotations{}, 0, ErrInvalid
	}
	if budget <= 0 {
		return Annotations{}, 0, ErrBudget
	}
	st, err := r.root.Lstat("annotations/" + ref.key() + ".json")
	if err != nil {
		return Annotations{}, 0, err
	}
	if !st.Mode().IsRegular() {
		return Annotations{}, 0, ErrInvalid
	}
	if st.Size() > budget || st.Size() > maxAnnotationBytes {
		return Annotations{}, 0, ErrBudget
	}
	a, err := r.describe(ref, allow, st.Size())
	return a, st.Size(), err
}

func (r *Registry) describe(ref Ref, allow Permit, limit int64) (Annotations, error) {
	m, err := r.metadata(ref)
	if err != nil {
		return Annotations{}, err
	}
	var a Annotations
	if err := r.load("annotations", ref, &a, limit); err != nil {
		return Annotations{}, err
	}
	if err := a.validate(m); err != nil {
		return Annotations{}, err
	}
	edges := a.Edges[:0]
	for _, edge := range a.Edges {
		if allow(edge.Target, MetadataOnly) {
			edges = append(edges, edge)
		}
	}
	a.Edges = edges
	return a, nil
}

// ReadOriginal checks the full local object digest before returning
// only the authorized byte window. The host owns media decoding.
func (r *Registry) ReadOriginal(ref Ref, allow Permit, offset, length, budget int64) ([]byte, error) {
	if allow == nil || !allow(ref, MetadataOnly) || !allow(ref, Original) {
		return nil, ErrDenied
	}
	if offset < 0 || length <= 0 || length > budget || length > 64<<20 {
		return nil, ErrBudget
	}
	m, err := r.metadata(ref)
	if err != nil {
		return nil, err
	}
	return r.readRange(m, offset, length)
}

func (r *Registry) readRange(m Metadata, offset, length int64) ([]byte, error) {
	if offset > m.Bytes || length > m.Bytes-offset {
		return nil, ErrBudget
	}
	f, err := r.root.Open(m.URI)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.CopyN(h, f, offset); err != nil {
		return nil, err
	}
	data := make([]byte, length)
	if _, err := io.ReadFull(io.TeeReader(f, h), data); err != nil {
		return nil, err
	}
	n, err := io.Copy(h, f)
	if err != nil {
		return nil, err
	}
	if n != m.Bytes-offset-length || hex.EncodeToString(h.Sum(nil)) != m.SHA256 {
		return nil, ErrConflict
	}
	return data, nil
}
