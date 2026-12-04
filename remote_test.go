package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func fakeDirectory(t *testing.T, hits *int32, paths *[]string) *httptest.Server {
	var mu sync.Mutex
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(hits, 1)
		mu.Lock()
		*paths = append(*paths, r.URL.Path)
		mu.Unlock()
		time.Sleep(30 * time.Millisecond)
		switch r.URL.Path {
		case "/channels/search":
			json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{
				{"id": "C3", "name": "archived-lounge-for-rams-2020"}, {"id": "C2", "name": "lounge-gc"},
				{"id": "C0", "name": "lounge"}, {"id": "C9", "name": "who-sane"}, {"id": "C4", "name": "duped-lounge"},
			}})
		case "/users/search":
			json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{
				{"id": "U1", "name": "euanripper2", "real_name": "Euan Ripper", "display_name": "euan"},
				{"id": "U2", "name": "euan", "real_name": "Euan", "display_name": ""},
				{"id": "U3", "name": "x", "real_name": "Kate (凯特)", "display_name": "Kate (凯特)"},
			}})
		default:
			w.WriteHeader(404)
		}
	}))
}

func TestRemoteChannelRankingAndExactLookup(t *testing.T) {
	var hits int32
	var paths []string
	srv := fakeDirectory(t, &hits, &paths)
	defer srv.Close()
	r := NewRemote(srv.URL)
	cs, err := r.SearchChannels(context.Background(), "#lounge", 5)
	if err != nil || cs[0].Name != "lounge" || cs[1].Name != "lounge-gc" || cs[len(cs)-1].Name != "archived-lounge-for-rams-2020" {
		t.Fatalf("%+v %v", cs, err)
	}
	if c, ok := r.ChannelByName(context.Background(), "Lounge"); !ok || c.ID != "C0" {
		t.Fatal("exact lookup")
	}
	if _, ok := r.ChannelByName(context.Background(), "lounge-g"); ok {
		t.Fatal("prefix is not an exact match")
	}
	if atomic.LoadInt32(&hits) != 2 { // "lounge" shared by search+lookup, "lounge-g" separate
		t.Fatalf("expected the cache to absorb repeats, got %d requests", hits)
	}
}

func TestRemoteUsersWithSpacesAndUnicode(t *testing.T) {
	var hits int32
	var paths []string
	srv := fakeDirectory(t, &hits, &paths)
	defer srv.Close()
	r := NewRemote(srv.URL)
	if us := r.UsersByName(context.Background(), "@Kate (凯特)"); len(us) != 1 || us[0].ID != "U3" {
		t.Fatalf("%+v", us)
	}
	us, _ := r.SearchUsers(context.Background(), "euan", 5)
	if len(us) < 2 || us[0].Name != "euan" && us[0].Name != "Euan" {
		t.Fatalf("%+v", us)
	}
	for _, p := range paths {
		if strings.HasPrefix(p, "/user/") {
			t.Fatalf("must never call the per-user endpoint, saw %s", p)
		}
	}
}

func TestRemoteCoalescesConcurrentIdenticalQueries(t *testing.T) {
	var hits int32
	var paths []string
	srv := fakeDirectory(t, &hits, &paths)
	defer srv.Close()
	r := NewRemote(srv.URL)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); r.SearchChannels(context.Background(), "lounge", 5) }()
	}
	wg.Wait()
	if hits != 1 {
		t.Fatalf("20 identical concurrent searches made %d upstream requests", hits)
	}
}

func TestRemoteCircuitBreakerOpensAfterFailures(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(502)
	}))
	defer srv.Close()
	r := NewRemote(srv.URL)
	for i := 0; i < 5; i++ {
		if _, err := r.SearchChannels(context.Background(), "q"+string(rune('a'+i)), 5); err == nil {
			t.Fatal("expected error")
		}
	}
	before := atomic.LoadInt32(&hits)
	if _, err := r.SearchChannels(context.Background(), "another", 5); err == nil || atomic.LoadInt32(&hits) != before {
		t.Fatalf("breaker should short-circuit without calling upstream (err=%v)", err)
	}
	if !r.Status().Open {
		t.Fatal("status should show the circuit as open")
	}
}

func TestWorkspaceUsesRemoteWhenConfigured(t *testing.T) {
	var hits int32
	var paths []string
	srv := fakeDirectory(t, &hits, &paths)
	defer srv.Close()
	w := NewWorkspace(WorkspaceConfig{CacheDir: t.TempDir()}, nil, NewRemote(srv.URL))
	if got := w.SearchChannels(context.Background(), "lounge", 3); len(got) == 0 || got[0].ID != "C0" {
		t.Fatalf("%+v", got)
	}
	st := w.Status()
	if st.Directory == nil || st.Directory.Requests != 1 {
		t.Fatalf("%+v", st.Directory)
	}
}
