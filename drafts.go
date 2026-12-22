package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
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

// DraftStore keeps the one draft as a JSON file, plus time-spaced snapshots
// so a bad paste or an accidental select-all+delete is never the end of a
// long post. There is a single draft for the whole app: who is logged in (or
// whether anyone is, e.g. behind a forward-auth IP bypass) does not matter.
type DraftStore struct {
	dir string
	mu  sync.Mutex
	// SnapshotEvery is how often (at most) an older revision is archived.
	SnapshotEvery time.Duration
	KeepSnapshots int
}

func NewDraftStore(dir string) *DraftStore {
	s := &DraftStore{dir: dir, SnapshotEvery: 2 * time.Minute, KeepSnapshots: 80}
	if from, err := s.adoptLegacy(); err != nil {
		log.Printf("drafts: could not adopt the old per-user draft: %v", err)
	} else if from != "" {
		log.Printf("drafts: adopted the draft of %q as the single draft", from)
	}
	return s
}

// adoptLegacy migrates the old layout (one sub-directory per Remote-User,
// each with its own draft.json and history/) to the single-draft layout.
// It runs only while there is no draft.json at the top level, and moves up
// the most recently edited non-empty per-user draft together with its
// history. Other per-user directories are left untouched on disk.
func (s *DraftStore) adoptLegacy() (string, error) {
	if _, err := os.Stat(filepath.Join(s.dir, "draft.json")); err == nil {
		return "", nil
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	best, bestAt := "", time.Time{}
	for _, e := range entries {
		if !e.IsDir() || e.Name() == "history" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(s.dir, e.Name(), "draft.json"))
		if err != nil {
			continue
		}
		var d Draft
		if json.Unmarshal(b, &d) != nil || strings.TrimSpace(d.Text) == "" {
			continue
		}
		if best == "" || d.UpdatedAt.After(bestAt) {
			best, bestAt = e.Name(), d.UpdatedAt
		}
	}
	if best == "" {
		return "", nil
	}
	src := filepath.Join(s.dir, best)
	if _, err := os.Stat(filepath.Join(src, "history")); err == nil {
		if _, err := os.Stat(filepath.Join(s.dir, "history")); os.IsNotExist(err) {
			if err := os.Rename(filepath.Join(src, "history"), filepath.Join(s.dir, "history")); err != nil {
				return "", err
			}
		}
	}
	// draft.json moves last: its presence at the top level marks the migration as done.
	if err := os.Rename(filepath.Join(src, "draft.json"), filepath.Join(s.dir, "draft.json")); err != nil {
		return "", err
	}
	os.Remove(src) // only succeeds if now empty
	return best, nil
}

func (s *DraftStore) load() (Draft, error) {
	var d Draft
	b, err := os.ReadFile(filepath.Join(s.dir, "draft.json"))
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

func (s *DraftStore) Get() (Draft, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load()
}

// Save stores a new revision. baseRev must match the stored revision unless
// force is set; that is what makes two open tabs notice each other instead of
// silently clobbering.
func (s *DraftStore) Save(in Draft, baseRev int64, force bool) (Draft, error) {
	if len(in.Text) > maxDraftBytes {
		return Draft{}, fmt.Errorf("draft too large")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.load()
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
	dir := s.dir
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

func (s *DraftStore) Versions() []VersionInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	hist := filepath.Join(s.dir, "history")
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
		pv := strings.Join(strings.Fields(d.Text), " ")
		if r := []rune(pv); len(r) > 90 {
			pv = string(r[:90]) + "…"
		}
		out = append(out, VersionInfo{ID: strings.TrimSuffix(e.Name(), ".json"), Rev: d.Rev, UpdatedAt: d.UpdatedAt, Chars: len([]rune(d.Text)), Preview: pv})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out
}

var safeID = regexp.MustCompile(`^[0-9]{16}-r[0-9]+$`)

func (s *DraftStore) Version(id string) (Draft, error) {
	if !safeID.MatchString(id) {
		return Draft{}, os.ErrNotExist
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := os.ReadFile(filepath.Join(s.dir, "history", id+".json"))
	if err != nil {
		return Draft{}, err
	}
	var d Draft
	return d, json.Unmarshal(b, &d)
}

// Restore makes an archived version the live draft. The current text is
// always snapshotted first (bypassing the usual spacing) so restoring is undoable.
func (s *DraftStore) Restore(id string) (Draft, error) {
	old, err := s.Version(id)
	if err != nil {
		return Draft{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.load()
	if err != nil {
		return cur, err
	}
	dir := s.dir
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
