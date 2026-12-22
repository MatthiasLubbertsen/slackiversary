package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDraftSaveConflictAndRevisions(t *testing.T) {
	s := NewDraftStore(t.TempDir())
	d, err := s.Save("a", Draft{Text: "one"}, 0, false)
	if err != nil || d.Rev != 1 {
		t.Fatal(err, d)
	}
	if _, err := s.Save("a", Draft{Text: "two"}, 0, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale base must conflict, got %v", err)
	}
	if d, _ = s.Save("a", Draft{Text: "two"}, 1, false); d.Rev != 2 {
		t.Fatal(d)
	}
	if d, _ = s.Save("a", Draft{Text: "three"}, 0, true); d.Rev != 3 {
		t.Fatalf("force overwrites: %+v", d)
	}
	if d, _ = s.Save("a", Draft{Text: "three"}, 3, false); d.Rev != 3 {
		t.Fatal("unchanged save must not bump rev")
	}
}

func TestMultipleDraftsListNewestFirstAndDelete(t *testing.T) {
	s := NewDraftStore(t.TempDir())
	if len(s.List()) != 0 {
		t.Fatal("fresh store must be empty")
	}
	a, b := s.NewID(), s.NewID()
	if a == b {
		t.Fatal("ids must differ")
	}
	s.Save(a, Draft{Text: "first post"}, 0, false)
	time.Sleep(2 * time.Millisecond)
	s.Save(b, Draft{Text: "second   post\nwith a second line"}, 0, false)
	// an untouched new draft is not stored at all
	s.Save(s.NewID(), Draft{Text: ""}, 0, false)
	l := s.List()
	if len(l) != 2 || l[0].ID != b || l[0].Preview != "second post with a second line" || l[1].ID != a || l[1].Chars != 10 {
		t.Fatalf("%+v", l)
	}
	// drafts do not bleed into each other
	if d, _ := s.Get(a); d.Text != "first post" || d.Rev != 1 {
		t.Fatalf("%+v", d)
	}
	time.Sleep(2 * time.Millisecond)
	s.Save(a, Draft{Text: "first post, edited"}, 1, false)
	if l = s.List(); l[0].ID != a {
		t.Fatalf("edited draft must move to the top: %+v", l)
	}
	if err := s.Delete(b); err != nil {
		t.Fatal(err)
	}
	if l = s.List(); len(l) != 1 || l[0].ID != a {
		t.Fatalf("%+v", l)
	}
	if d, _ := s.Get(b); d.Text != "" {
		t.Fatal("deleted draft still readable")
	}
	// deleted means moved aside, not destroyed
	if es, _ := os.ReadDir(filepath.Join(s.dir, ".trash")); len(es) != 1 {
		t.Fatalf("trash: %v", es)
	}
	if s.Delete(b) == nil {
		t.Fatal("deleting twice must fail")
	}
}

func TestOldPerUserFoldersShowUpAsDrafts(t *testing.T) {
	dir := t.TempDir()
	at := time.Now().UTC().Add(-time.Hour)
	if err := writeJSONAtomic(filepath.Join(dir, "matthias", "draft.json"), Draft{Text: "the real post", Rev: 7, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	old := Draft{Text: "older", Rev: 3, UpdatedAt: at.Add(-time.Hour)}
	if err := writeJSONAtomic(filepath.Join(dir, "matthias", "history", fmt.Sprintf("%016d-r%d.json", old.UpdatedAt.UnixMilli(), old.Rev)), old); err != nil {
		t.Fatal(err)
	}
	s := NewDraftStore(dir)
	l := s.List()
	if len(l) != 1 || l[0].ID != "matthias" || l[0].Rev != 7 {
		t.Fatalf("%+v", l)
	}
	if vs := s.Versions("matthias"); len(vs) != 1 || vs[0].Preview != "older" {
		t.Fatalf("history lost: %+v", vs)
	}
	if d, err := s.Save("matthias", Draft{Text: "the real post, continued"}, 7, false); err != nil || d.Rev != 8 {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestBadDraftIDsAreRejected(t *testing.T) {
	s := NewDraftStore(t.TempDir())
	for _, id := range []string{"", "../x", "a/b", "..", ".trash", "a..b", "UPPER", strings.Repeat("a", 65)} {
		if _, err := s.Save(id, Draft{Text: "evil"}, 0, false); !errors.Is(err, ErrBadID) {
			t.Fatalf("%q accepted: %v", id, err)
		}
		if _, err := s.Get(id); !errors.Is(err, ErrBadID) {
			t.Fatalf("%q readable: %v", id, err)
		}
		if err := s.Delete(id); !errors.Is(err, ErrBadID) {
			t.Fatalf("%q deletable: %v", id, err)
		}
	}
	if es, _ := os.ReadDir(s.dir); len(es) != 0 {
		t.Fatalf("something was written: %v", es)
	}
}

func TestSnapshotsAndRestore(t *testing.T) {
	s := NewDraftStore(t.TempDir())
	s.SnapshotEvery = 0
	for i, txt := range []string{"v1", "v2", "v3"} {
		if _, err := s.Save("a", Draft{Text: txt}, int64(i), false); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	vs := s.Versions("a")
	if len(vs) != 2 || vs[0].Preview != "v2" {
		t.Fatalf("versions: %+v", vs)
	}
	d, err := s.Restore("a", vs[1].ID) // v1
	if err != nil || d.Text != "v1" || d.Rev != 4 {
		t.Fatalf("%+v %v", d, err)
	}
	// restoring snapshotted v3 first, so it is not lost
	found := false
	for _, v := range s.Versions("a") {
		if v.Preview == "v3" {
			found = true
		}
	}
	if !found {
		t.Fatal("current text was not snapshotted before restore")
	}
	if _, err := s.Version("a", "../../x"); err == nil {
		t.Fatal("bad id accepted")
	}
}
