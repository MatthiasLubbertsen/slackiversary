package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxDraftBytes = 2 << 20

type Draft struct {
	Text      string            `json:"text"`
	Refs      map[string]string `json:"refs,omitempty"` // "@name" (lowercase) -> user ID chosen via autocomplete
	Mode      string            `json:"mode,omitempty"` // "para" | "line"
	Rev       int64             `json:"rev"`
	UpdatedAt time.Time         `json:"updatedAt"`
}

type VersionInfo struct {
	ID        string    `json:"id"`
	Rev       int64     `json:"rev"`
	UpdatedAt time.Time `json:"updatedAt"`
	Chars     int       `json:"chars"`
	Preview   string    `json:"preview"`
}

var ErrConflict = errors.New("draft changed elsewhere")

// DraftInfo is one row of the draft list.
type DraftInfo struct {
	ID        string    `json:"id"`
	Rev       int64     `json:"rev"`
	UpdatedAt time.Time `json:"updatedAt"`
	Chars     int       `json:"chars"`
	Preview   string    `json:"preview"`
}

var ErrBadID = errors.New("bad draft id")

// DraftStore keeps any number of drafts, each a directory with a draft.json
// plus time-spaced snapshots, so a bad paste or an accidental
// select-all+delete is never the end of a long post.
//
// The app is single-user: drafts belong to nobody, and who is logged in (or
// whether anyone is, e.g. behind a forward-auth IP bypass) does not matter.
// The layout is the same as the old per-user one, so a directory that used
// to be "the draft of user X" simply shows up as a draft with id X.
type DraftStore struct {
	dir string
	mu  sync.Mutex
	// SnapshotEvery is how often (at most) an older revision is archived.
	SnapshotEvery time.Duration
	KeepSnapshots int
}

func NewDraftStore(dir string) *DraftStore {
	return &DraftStore{dir: dir, SnapshotEvery: 2 * time.Minute, KeepSnapshots: 80}
}

// A draft id is a plain directory name: no separators, no leading dot.
var safeDraftID = regexp.MustCompile(`^[a-z0-9_@-][a-z0-9._@-]{0,63}$`)

func (s *DraftStore) draftDir(id string) (string, error) {
	if !safeDraftID.MatchString(id) || strings.Contains(id, "..") {
		return "", ErrBadID
	}
	return filepath.Join(s.dir, id), nil
}

// NewID returns an id for a draft that does not exist yet. Nothing is
// written until the first non-empty save.
func (s *DraftStore) NewID() string {
	var b [3]byte
	rand.Read(b[:])
	return "d" + strconv.FormatInt(time.Now().UnixMilli(), 36) + hex.EncodeToString(b[:])
}

func preview(text string, max int) string {
	pv := strings.Join(strings.Fields(text), " ")
	if r := []rune(pv); len(r) > max {
		pv = string(r[:max]) + "…"
	}
	return pv
}

// List returns every stored draft, most recently edited first.
func (s *DraftStore) List() []DraftInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, _ := os.ReadDir(s.dir)
	out := []DraftInfo{}
	for _, e := range entries {
		if !e.IsDir() || !safeDraftID.MatchString(e.Name()) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(s.dir, e.Name(), "draft.json"))
		if err != nil {
			continue
		}
		var d Draft
		if json.Unmarshal(b, &d) != nil {
			continue
		}
		out = append(out, DraftInfo{ID: e.Name(), Rev: d.Rev, UpdatedAt: d.UpdatedAt, Chars: len([]rune(d.Text)), Preview: preview(d.Text, 120)})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Delete moves a draft and its history to .trash inside the data directory
// instead of removing it, so a wrong click is recoverable by hand.
func (s *DraftStore) Delete(id string) error {
	dir, err := s.draftDir(id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := os.Stat(dir); err != nil {
		return err
	}
	trash := filepath.Join(s.dir, ".trash")
	if err := os.MkdirAll(trash, 0o755); err != nil {
		return err
	}
	return os.Rename(dir, filepath.Join(trash, fmt.Sprintf("%s-%d", id, time.Now().UnixMilli())))
}

func (s *DraftStore) load(id string) (Draft, error) {
	var d Draft
	dir, err := s.draftDir(id)
	if err != nil {
		return d, err
	}
	b, err := os.ReadFile(filepath.Join(dir, "draft.json"))
	if os.IsNotExist(err) {
		return Draft{Mode: "line"}, nil
	}
	if err != nil {
		return d, err
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return d, fmt.Errorf("corrupt draft: %w", err)
	}
	return d, nil
}

func (s *DraftStore) Get(id string) (Draft, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load(id)
}

// Save stores a new revision. baseRev must match the stored revision unless
// force is set; that is what makes two open tabs notice each other instead of
// silently clobbering.
func (s *DraftStore) Save(id string, in Draft, baseRev int64, force bool) (Draft, error) {
	if len(in.Text) > maxDraftBytes {
		return Draft{}, fmt.Errorf("draft too large")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.load(id)
	if err != nil {
		return cur, err
	}
	if !force && cur.Rev != baseRev {
		return cur, ErrConflict
	}
	if in.Mode != "para" {
		in.Mode = "line"
	}
	if cur.Text == in.Text && cur.Mode == in.Mode && sameRefs(cur.Refs, in.Refs) {
		return cur, nil // nothing changed: don't bump the revision
	}
	dir, _ := s.draftDir(id)
	if cur.Rev > 0 && cur.Text != "" {
		s.snapshotLocked(dir, cur, false)
	}
	in.Rev = cur.Rev + 1
	in.UpdatedAt = time.Now().UTC()
	if err := writeJSONAtomic(filepath.Join(dir, "draft.json"), in); err != nil {
		return cur, err
	}
	return in, nil
}

func sameRefs(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func (s *DraftStore) snapshotLocked(dir string, old Draft, force bool) {
	hist := filepath.Join(dir, "history")
	entries, _ := os.ReadDir(hist)
	// newest snapshot name is lexicographically last (zero-padded unix millis)
	if n := len(entries); n > 0 && !force {
		var last Draft
		if b, err := os.ReadFile(filepath.Join(hist, entries[n-1].Name())); err == nil && json.Unmarshal(b, &last) == nil {
			if old.UpdatedAt.Sub(last.UpdatedAt) < s.SnapshotEvery {
				return
			}
		}
	}
	name := fmt.Sprintf("%016d-r%d.json", old.UpdatedAt.UnixMilli(), old.Rev)
	if err := writeJSONAtomic(filepath.Join(hist, name), old); err != nil {
		return
	}
	entries, _ = os.ReadDir(hist)
	for i := 0; i < len(entries)-s.KeepSnapshots; i++ {
		os.Remove(filepath.Join(hist, entries[i].Name()))
	}
}

func (s *DraftStore) Versions(id string) []VersionInfo {
	dir, err := s.draftDir(id)
	if err != nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	hist := filepath.Join(dir, "history")
	entries, _ := os.ReadDir(hist)
	var out []VersionInfo
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(hist, e.Name()))
		if err != nil {
			continue
		}
		var d Draft
		if json.Unmarshal(b, &d) != nil {
			continue
		}
		out = append(out, VersionInfo{ID: strings.TrimSuffix(e.Name(), ".json"), Rev: d.Rev, UpdatedAt: d.UpdatedAt, Chars: len([]rune(d.Text)), Preview: preview(d.Text, 90)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out
}

var safeID = regexp.MustCompile(`^[0-9]{16}-r[0-9]+$`)

func (s *DraftStore) Version(id, version string) (Draft, error) {
	dir, err := s.draftDir(id)
	if err != nil || !safeID.MatchString(version) {
		return Draft{}, os.ErrNotExist
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := os.ReadFile(filepath.Join(dir, "history", version+".json"))
	if err != nil {
		return Draft{}, err
	}
	var d Draft
	return d, json.Unmarshal(b, &d)
}

// Restore makes an archived version the live draft. The current text is
// always snapshotted first (bypassing the usual spacing) so restoring is undoable.
func (s *DraftStore) Restore(id, version string) (Draft, error) {
	old, err := s.Version(id, version)
	if err != nil {
		return Draft{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.load(id)
	if err != nil {
		return cur, err
	}
	dir, _ := s.draftDir(id)
	if cur.Rev > 0 && cur.Text != "" {
		s.snapshotLocked(dir, cur, true)
	}
	old.Rev = cur.Rev + 1
	old.UpdatedAt = time.Now().UTC()
	if old.Mode != "para" {
		old.Mode = "line"
	}
	return old, writeJSONAtomic(filepath.Join(dir, "draft.json"), old)
}
