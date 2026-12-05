package main

import (
	"context"
	"testing"
	"time"
)

func testWS() *Workspace {
	w := NewWorkspace(WorkspaceConfig{CacheDir: ""}, nil)
	w.setEmoji(map[string]string{"party-parrot": "http://x/p.png", "parrot": "alias:party-parrot", "loop1": "alias:loop2", "loop2": "alias:loop1", "tada": "http://x/custom-tada.png"}, time.Now())
	w.setChannels([]Channel{{ID: "C1", Name: "ship", Members: 10}, {ID: "C2", Name: "shipwrights", Members: 500}, {ID: "C3", Name: "relationship", Members: 9000}}, time.Now())
	w.setUsers([]*User{
		{ID: "U1", Name: "alex", Real: "Alex Rivera", Handle: "alex"},
		{ID: "U2", Name: "alex", Real: "Alex Nakamura", Handle: "alex2"},
		{ID: "U3", Name: "", Real: "Zed Zed", Handle: "zz"},
		{ID: "U4", Name: "alexa-gone", Deleted: true},
	}, time.Now(), true, 1)
	return w
}

func TestEmojiAliasesAndOverrides(t *testing.T) {
	w := testWS()
	if r, ok := w.ResolveEmoji("parrot"); !ok || r.URL != "http://x/p.png" {
		t.Fatalf("alias: %+v", r)
	}
	if _, ok := w.ResolveEmoji("loop1"); ok {
		t.Fatal("alias loop must not resolve")
	}
	if r, _ := w.ResolveEmoji("tada"); r.URL == "" {
		t.Fatal("custom emoji should override the standard one")
	}
	if r, ok := w.ResolveEmoji("wave"); !ok || r.Char == "" || len(r.Skin) != 5 {
		t.Fatalf("standard emoji with skin tones: %+v", r)
	}
	if _, ok := w.ResolveEmoji("skin-tone-3"); !ok {
		t.Fatal("skin-tone pseudo emoji")
	}
}

func TestEmojiSearchRanking(t *testing.T) {
	w := testWS()
	hits := w.SearchEmoji("parrot", 5)
	if len(hits) < 2 || hits[0].Name != "parrot" || !hits[0].Custom {
		t.Fatalf("exact match should lead: %+v", hits)
	}
	if h := w.SearchEmoji("tada", 3); !h[0].Custom {
		t.Fatalf("custom tada should win: %+v", h)
	}
}

func TestChannelSearchPrefixBeatsSubstring(t *testing.T) {
	w := testWS()
	got := w.SearchChannels(ctx0, "ship", 5)
	if got[0].Name != "ship" || got[1].Name != "shipwrights" || got[2].Name != "relationship" {
		t.Fatalf("%+v", got)
	}
}

func TestUserSearchAndNames(t *testing.T) {
	w := testWS()
	if got := w.SearchUsers(ctx0, "alex", 10); len(got) != 2 {
		t.Fatalf("deleted users must be hidden: %+v", got)
	}
	if got := w.SearchUsers(ctx0, "zed", 10); len(got) != 1 || got[0].Name != "Zed Zed" {
		t.Fatalf("falls back to real name: %+v", got)
	}
	if len(w.UsersByName(ctx0, "@Alex")) != 2 {
		t.Fatal("ambiguous name should return both")
	}
	if u, ok := w.UserByID("U4"); !ok || !u.Deleted {
		t.Fatal("deleted users still resolve by ID")
	}
}

var ctx0 = context.Background()
