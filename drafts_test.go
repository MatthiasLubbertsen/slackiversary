package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDraftSaveConflictAndRevisions(t *testing.T) {
	s := NewDraftStore(t.TempDir())
	d, err := s.Save(Draft{Text: "one"}, 0, false)
	if err != nil || d.Rev != 1 {
		t.Fatal(err, d)
	}
	if _, err := s.Save(Draft{Text: "two"}, 0, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale base must conflict, got %v", err)
	}
	if d, _ = s.Save(Draft{Text: "two"}, 1, false); d.Rev != 2 {
		t.Fatal(d)
	}
	if d, _ = s.Save(Draft{Text: "three"}, 0, true); d.Rev != 3 {
		t.Fatalf("force overwrites: %+v", d)
	}
	if d, _ = s.Save(Draft{Text: "three"}, 3, false); d.Rev != 3 {
		t.Fatal("unchanged save must not bump rev")
	}
}

func writeLegacy(t *testing.T, dir, user string, d Draft, snaps ...Draft) {
	t.Helper()
	if err := writeJSONAtomic(filepath.Join(dir, user, "draft.json"), d); err != nil {
		t.Fatal(err)
	}
	for _, o := range snaps {
		name := fmt.Sprintf("%016d-r%d.json", o.UpdatedAt.UnixMilli(), o.Rev)
		if err := writeJSONAtomic(filepath.Join(dir, user, "history", name), o); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLegacyPerUserDraftIsAdoptedWithHistory(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	writeLegacy(t, dir, "matthias", Draft{Text: "the real post", Rev: 7, UpdatedAt: now.Add(-time.Hour)},
		Draft{Text: "older", Rev: 3, UpdatedAt: now.Add(-2 * time.Hour)})
	writeLegacy(t, dir, "ssu", Draft{Text: "stale", Rev: 2, UpdatedAt: now.Add(-48 * time.Hour)})
	// an anonymous visit that saved nothing useful must never win, however recent
	writeLegacy(t, dir, "default", Draft{Text: "  ", Rev: 1, UpdatedAt: now})

	s := NewDraftStore(dir)
	d, err := s.Get()
	if err != nil || d.Text != "the real post" || d.Rev != 7 {
		t.Fatalf("wrong draft adopted: %+v %v", d, err)
	}
	if vs := s.Versions(); len(vs) != 1 || vs[0].Preview != "older" {
		t.Fatalf("history not adopted: %+v", vs)
	}
	// saving continues from the adopted revision
	if d, err = s.Save(Draft{Text: "the real post, continued"}, 7, false); err != nil || d.Rev != 8 {
		t.Fatalf("%+v %v", d, err)
	}
	// a restart must not migrate again (and must not pick up ssu's draft)
	if d, _ = NewDraftStore(dir).Get(); d.Text != "the real post, continued" {
		t.Fatalf("second start changed the draft: %+v", d)
	}
	if _, err := os.Stat(filepath.Join(dir, "ssu", "draft.json")); err != nil {
		t.Fatal("other per-user drafts must be left on disk")
	}
}

func TestFreshStoreStartsEmpty(t *testing.T) {
	s := NewDraftStore(filepath.Join(t.TempDir(), "nope"))
	if d, err := s.Get(); err != nil || d.Text != "" || d.Rev != 0 {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestSnapshotsAndRestore(t *testing.T) {
	s := NewDraftStore(t.TempDir())
	s.SnapshotEvery = 0
	for i, txt := range []string{"v1", "v2", "v3"} {
		if _, err := s.Save(Draft{Text: txt}, int64(i), false); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	vs := s.Versions()
	if len(vs) != 2 || vs[0].Preview != "v2" {
		t.Fatalf("versions: %+v", vs)
	}
	d, err := s.Restore(vs[1].ID) // v1
	if err != nil || d.Text != "v1" || d.Rev != 4 {
		t.Fatalf("%+v %v", d, err)
	}
	// restoring snapshotted v3 first, so it is not lost
	found := false
	for _, v := range s.Versions() {
		if v.Preview == "v3" {
			found = true
		}
	}
	if !found {
		t.Fatal("current text was not snapshotted before restore")
	}
	if _, err := s.Version("../../x"); err == nil {
		t.Fatal("bad id accepted")
	}
}
