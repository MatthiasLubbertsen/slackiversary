package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testServer(t *testing.T) *Server {
	ws := testWS()
	return NewServer(Config{AnniversaryAt: "12-21T15:53", AnniversaryTZ: "Europe/Amsterdam", FallbackTeam: "Hack Club"}, ws, NewDraftStore(t.TempDir()))
}

func do(s *Server, method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestOneDraftWhoeverAsks(t *testing.T) {
	s := testServer(t)
	h := map[string]string{"Remote-User": "matthias", "Remote-Name": "Matthias"}
	if w := do(s, "PUT", "/api/draft", `{"text":"hello","baseRev":0}`, h); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	// another login, and no login at all (forward-auth IP bypass), see the same draft
	for _, hdr := range []map[string]string{h, {"Remote-User": "ssu"}, nil} {
		var d Draft
		json.Unmarshal(do(s, "GET", "/api/draft", "", hdr).Body.Bytes(), &d)
		if d.Text != "hello" || d.Rev != 1 {
			t.Fatalf("%v sees %+v", hdr, d)
		}
	}
	if w := do(s, "PUT", "/api/draft", `{"text":"hello there","baseRev":1}`, nil); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	var d Draft
	json.Unmarshal(do(s, "GET", "/api/draft", "", h).Body.Bytes(), &d)
	if d.Text != "hello there" {
		t.Fatalf("%+v", d)
	}
}

func TestDraftsAPI(t *testing.T) {
	s := testServer(t)
	type out struct {
		ID   string `json:"id"`
		Text string `json:"text"`
		Rev  int64  `json:"rev"`
	}
	get := func(q string) (o out) {
		json.Unmarshal(do(s, "GET", "/api/draft"+q, "", nil).Body.Bytes(), &o)
		return
	}
	list := func() []DraftInfo {
		var l struct{ Drafts []DraftInfo }
		json.Unmarshal(do(s, "GET", "/api/drafts", "", nil).Body.Bytes(), &l)
		return l.Drafts
	}
	first := get("")
	if first.ID == "" || first.Text != "" || len(list()) != 0 {
		t.Fatalf("empty app: %+v %v", first, list())
	}
	do(s, "PUT", "/api/draft?d="+first.ID, `{"text":"post one","baseRev":0}`, nil)
	var nw out
	json.Unmarshal(do(s, "POST", "/api/drafts", "{}", nil).Body.Bytes(), &nw)
	if nw.ID == "" || nw.ID == first.ID {
		t.Fatalf("new id: %+v", nw)
	}
	time.Sleep(2 * time.Millisecond)
	if w := do(s, "PUT", "/api/draft?d="+nw.ID, `{"text":"post two","baseRev":0}`, nil); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if l := list(); len(l) != 2 || l[0].ID != nw.ID || l[1].Preview != "post one" {
		t.Fatalf("%+v", l)
	}
	if a, b := get("?d="+first.ID), get("?d="+nw.ID); a.Text != "post one" || b.Text != "post two" {
		t.Fatalf("%+v %+v", a, b)
	}
	// no ?d= means the most recently edited draft
	if d := get(""); d.ID != nw.ID {
		t.Fatalf("default draft: %+v", d)
	}
	if w := do(s, "DELETE", "/api/drafts/"+nw.ID, "{}", nil); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if d := get(""); d.ID != first.ID || len(list()) != 1 {
		t.Fatalf("after delete: %+v", d)
	}
	if w := do(s, "DELETE", "/api/drafts/"+nw.ID, "{}", nil); w.Code != 404 {
		t.Fatalf("delete twice: %d", w.Code)
	}
	if w := do(s, "GET", "/api/draft?d=../../etc", "", nil); w.Code != 400 {
		t.Fatalf("bad id: %d", w.Code)
	}
	if w := do(s, "PUT", "/api/draft?d=A%2Fb", `{"text":"x","baseRev":0}`, nil); w.Code != 400 {
		t.Fatalf("bad id on save: %d", w.Code)
	}
}

func TestInitName(t *testing.T) {
	s := testServer(t)
	name := func(hdr map[string]string) any {
		var init map[string]any
		json.Unmarshal(do(s, "GET", "/api/init", "", hdr).Body.Bytes(), &init)
		if init["team"] != "Hack Club" {
			t.Fatalf("%v", init)
		}
		return init["name"]
	}
	if n := name(map[string]string{"Remote-User": "matthias", "Remote-Name": "Matthias L"}); n != "Matthias L" {
		t.Fatalf("header name: %v", n)
	}
	if n := name(nil); n != "" {
		t.Fatalf("no header, no AUTHOR_NAME: %v", n)
	}
	s.cfg.AuthorName = "Matthias"
	if n := name(nil); n != "Matthias" {
		t.Fatalf("AUTHOR_NAME on a bypassed request: %v", n)
	}
	if n := name(map[string]string{"Remote-Name": "ssu"}); n != "Matthias" {
		t.Fatalf("AUTHOR_NAME must win: %v", n)
	}
}

func TestPutConflictReturns409WithCurrent(t *testing.T) {
	s := testServer(t)
	do(s, "PUT", "/api/draft", `{"text":"a","baseRev":0}`, nil)
	w := do(s, "PUT", "/api/draft", `{"text":"b","baseRev":0}`, nil)
	if w.Code != 409 || !strings.Contains(w.Body.String(), `"text":"a"`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestMutationsRequireJSON(t *testing.T) {
	s := testServer(t)
	r := httptest.NewRequest("PUT", "/api/draft", strings.NewReader(`{}`))
	r.Header.Set("Content-Type", "text/plain")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 415 {
		t.Fatal(w.Code)
	}
}

func TestResolveAndSuggest(t *testing.T) {
	s := testServer(t)
	w := do(s, "POST", "/api/resolve", `{"emoji":["parrot","wave","nope"],"channels":["ship"],"userNames":["alex","zed zed"],"userIds":["U1"]}`, nil)
	var r struct {
		Emoji     map[string]EmojiRes
		Channels  map[string]Channel
		UsersByID map[string]userOut   `json:"usersById"`
		ByName    map[string][]userOut `json:"usersByName"`
	}
	json.Unmarshal(w.Body.Bytes(), &r)
	if r.Emoji["parrot"].URL == "" || r.Emoji["wave"].Char == "" || len(r.Emoji) != 2 || r.Channels["ship"].ID != "C1" || len(r.ByName["alex"]) != 2 || r.UsersByID["U1"].Name != "alex" {
		t.Fatalf("%s", w.Body.String())
	}
	w = do(s, "GET", "/api/suggest?type=channel&q=ship", "", nil)
	if !strings.Contains(w.Body.String(), `"ship"`) {
		t.Fatal(w.Body.String())
	}
	if do(s, "GET", "/api/suggest?type=zzz", "", nil).Code != 400 {
		t.Fatal("bad type accepted")
	}
}

func TestStaticAndSecurityHeaders(t *testing.T) {
	s := testServer(t)
	w := do(s, "GET", "/", "", nil)
	if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Security-Policy"), "script-src 'self'") || w.Header().Get("ETag") == "" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	if do(s, "GET", "/mrkdwn.js", "", nil).Code != 200 || do(s, "GET", "/nope", "", nil).Code != 404 {
		t.Fatal("static routing")
	}
	_ = time.Now
}

func TestFraming(t *testing.T) {
	s := testServer(t)
	w := do(s, "GET", "/", "", nil)
	if w.Header().Get("X-Frame-Options") != "DENY" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatalf("framing must be refused by default: %v", w.Header())
	}
	s.cfg.FrameAncestors = frameAncestors("  http://homeassistant.local:8123   https://ha.example.com ")
	w = do(s, "GET", "/", "", nil)
	if w.Header().Get("X-Frame-Options") != "" || !strings.HasSuffix(w.Header().Get("Content-Security-Policy"), "frame-ancestors http://homeassistant.local:8123 https://ha.example.com") {
		t.Fatalf("%v", w.Header())
	}
	for _, bad := range []string{"*; script-src *", "a,b", "\"x\""} {
		if frameAncestors(bad) != "" {
			t.Fatalf("%q accepted", bad)
		}
	}
	if frameAncestors("*") != "*" {
		t.Fatal("* must be allowed")
	}
}
