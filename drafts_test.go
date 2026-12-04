package main

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDraftSaveConflictAndRevisions(t *testing.T) {
	s := NewDraftStore(t.TempDir())
	d, err := s.Save("matthias", Draft{Text: "one"}, 0, false)
	if err != nil || d.Rev != 1 {
		t.Fatal(err, d)
	}
	if _, err := s.Save("matthias", Draft{Text: "two"}, 0, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale base must conflict, got %v", err)
	}
	if d, _ = s.Save("matthias", Draft{Text: "two"}, 1, false); d.Rev != 2 {
		t.Fatal(d)
	}
	if d, _ = s.Save("matthias", Draft{Text: "three"}, 0, true); d.Rev != 3 {
		t.Fatalf("force overwrites: %+v", d)
	}
	if d, _ = s.Save("matthias", Draft{Text: "three"}, 3, false); d.Rev != 3 {
		t.Fatal("unchanged save must not bump rev")
	}
}

func TestDraftsAreIsolatedPerUserAndHeaderIsSanitised(t *testing.T) {
	s := NewDraftStore(t.TempDir())
	s.Save("alice", Draft{Text: "a"}, 0, false)
	s.Save("../../etc/passwd", Draft{Text: "evil"}, 0, false)
	if d, _ := s.Get("bob"); d.Text != "" {
		t.Fatal("bob sees alice's draft")
	}
	if d, _ := s.Get("alice"); d.Text != "a" {
		t.Fatal("alice lost her draft")
	}
	dir := s.userDir("../../etc/passwd")
	if filepath.Dir(dir) != s.dir || strings.ContainsAny(filepath.Base(dir), "/\\") {
		t.Fatalf("path escape: %s", dir)
	}
}

func TestSnapshotsAndRestore(t *testing.T) {
	s := NewDraftStore(t.TempDir())
	s.SnapshotEvery = 0
	for i, txt := range []string{"v1", "v2", "v3"} {
		if _, err := s.Save("u", Draft{Text: txt}, int64(i), false); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	vs := s.Versions("u")
	if len(vs) != 2 || vs[0].Preview != "v2" {
		t.Fatalf("versions: %+v", vs)
	}
	d, err := s.Restore("u", vs[1].ID) // v1
	if err != nil || d.Text != "v1" || d.Rev != 4 {
		t.Fatalf("%+v %v", d, err)
	}
	// restoring snapshotted v3 first, so it is not lost
	found := false
	for _, v := range s.Versions("u") {
		if v.Preview == "v3" {
			found = true
		}
	}
	if !found {
		t.Fatal("current text was not snapshotted before restore")
	}
	if _, err := s.Version("u", "../../x"); err == nil {
		t.Fatal("bad id accepted")
	}
}
