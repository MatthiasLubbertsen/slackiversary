package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"
)

func fastClient(base string) (*SlackClient, *[]time.Duration) {
	c := NewSlackClient(base, "xoxb-test")
	var slept []time.Duration
	c.sleep = func(ctx context.Context, d time.Duration) error { slept = append(slept, d); return ctx.Err() }
	return c, &slept
}

func TestRetriesAfter429HonouringRetryAfter(t *testing.T) {
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&n, 1) == 1 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(429)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "emoji": map[string]string{"a": "b"}})
	}))
	defer srv.Close()
	c, _ := fastClient(srv.URL)
	var out struct{ Emoji map[string]string }
	if err := c.Call(context.Background(), "emoji.list", nil, &out); err != nil {
		t.Fatal(err)
	}
	if n != 2 || out.Emoji["a"] != "b" {
		t.Fatalf("calls=%d out=%v", n, out)
	}
	// the 429 must push the method's next slot out by ~Retry-After
	c.mu.Lock()
	until := time.Until(c.slots["emoji.list"])
	c.mu.Unlock()
	if until < 5*time.Second {
		t.Fatalf("slot only %v away, want >= ~7s", until)
	}
}

func TestPermanentErrorsDoNotRetry(t *testing.T) {
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&n, 1)
		json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "missing_scope", "needed": "users:read"})
	}))
	defer srv.Close()
	c, _ := fastClient(srv.URL)
	err := c.Call(context.Background(), "users.list", nil, nil)
	se, ok := err.(*SlackError)
	if !ok || se.Needed != "users:read" || n != 1 {
		t.Fatalf("err=%v calls=%d", err, n)
	}
}

func TestServerErrorsBackOffAndRecover(t *testing.T) {
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&n, 1) < 3 {
			w.WriteHeader(503)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()
	c, slept := fastClient(srv.URL)
	if err := c.Call(context.Background(), "auth.test", nil, nil); err != nil {
		t.Fatal(err)
	}
	if n != 3 || len(*slept) < 4 {
		t.Fatalf("calls=%d sleeps=%v", n, *slept)
	}
}

func TestPacingSpacesCallsPerMethod(t *testing.T) {
	c := NewSlackClient("http://x", "t")
	a, b := c.reserve("users.list"), c.reserve("users.list")
	other := c.reserve("emoji.list")
	if a > 50*time.Millisecond || b < 3*time.Second || other > 50*time.Millisecond {
		t.Fatalf("a=%v b=%v other=%v", a, b, other)
	}
}

func TestUsersCrawlPaginatesAndResumes(t *testing.T) {
	pages := map[string][]map[string]any{}
	mk := func(id, name string) map[string]any {
		return map[string]any{"id": id, "name": name, "profile": map[string]any{"display_name": name, "real_name": name + " Real"}}
	}
	pages[""] = []map[string]any{mk("U1", "ann"), mk("U2", "bob")}
	pages["c2"] = []map[string]any{mk("U3", "cy")}
	var cursors []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		cur := r.Form.Get("cursor")
		cursors = append(cursors, cur)
		next := ""
		if cur == "" {
			next = "c2"
		}
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "members": pages[cur], "response_metadata": map[string]string{"next_cursor": next}})
	}))
	defer srv.Close()
	c, _ := fastClient(srv.URL)
	w := NewWorkspace(WorkspaceConfig{CacheDir: t.TempDir(), ChannelTypes: "public_channel"}, c)
	w.refreshUsers(context.Background(), false)
	if len(cursors) != 2 || w.Status().Users.Count != 3 || !w.Status().Users.Complete {
		t.Fatalf("cursors=%v status=%+v", cursors, w.Status().Users)
	}
	if got := w.SearchUsers(context.Background(), "cy", 5); len(got) != 1 || got[0].ID != "U3" {
		t.Fatalf("search: %+v", got)
	}
	// a fresh process loads the finished index from disk without calling Slack
	w2 := NewWorkspace(WorkspaceConfig{CacheDir: w.cfg.CacheDir}, nil)
	if w2.Status().Users.Count != 3 {
		t.Fatalf("not restored from disk: %+v", w2.Status().Users)
	}
	_ = url.Values{}
}
