package main

import (
	"context"
	"crypto/sha1"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web
var webFS embed.FS

type Config struct {
	Addr          string
	DataDir       string
	AnniversaryAt string // "12-21T15:53"
	AnniversaryTZ string
	FallbackTeam  string
	AuthorName    string // optional fixed name on the message preview
	// FrameAncestors is a CSP frame-ancestors source list ("*", or origins
	// separated by spaces). Empty means the app cannot be framed.
	FrameAncestors string
}

type Server struct {
	cfg    Config
	ws     *Workspace
	drafts *DraftStore
	mux    *http.ServeMux
	start  time.Time

	cooldownMu sync.Mutex
	cooldown   map[string]time.Time
}

func NewServer(cfg Config, ws *Workspace, drafts *DraftStore) *Server {
	s := &Server{cfg: cfg, ws: ws, drafts: drafts, mux: http.NewServeMux(), start: time.Now(), cooldown: map[string]time.Time{}}
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok\n")) })
	s.mux.HandleFunc("GET /api/init", s.handleInit)
	s.mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.ws.Status()) })
	s.mux.HandleFunc("GET /api/suggest", s.handleSuggest)
	s.mux.HandleFunc("POST /api/resolve", s.handleResolve)
	s.mux.HandleFunc("POST /api/refresh", s.handleRefresh)
	s.mux.HandleFunc("GET /api/drafts", s.handleListDrafts)
	s.mux.HandleFunc("POST /api/drafts", s.handleNewDraft)
	s.mux.HandleFunc("DELETE /api/drafts/{id}", s.handleDeleteDraft)
	s.mux.HandleFunc("GET /api/draft", s.handleGetDraft)
	s.mux.HandleFunc("PUT /api/draft", s.handlePutDraft)
	s.mux.HandleFunc("GET /api/draft/versions", s.handleVersions)
	s.mux.HandleFunc("GET /api/draft/versions/{id}", s.handleVersion)
	s.mux.HandleFunc("POST /api/draft/restore", s.handleRestore)
	s.mux.Handle("/", staticHandler())
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	// Framing is refused unless FRAME_ANCESTORS names who may embed the app
	// (e.g. a Home Assistant dashboard). X-Frame-Options cannot express an
	// allow-list, so it is only sent in the deny case.
	fa := "'none'"
	if s.cfg.FrameAncestors != "" {
		fa = s.cfg.FrameAncestors
	} else {
		h.Set("X-Frame-Options", "DENY")
	}
	h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' https: http: data:; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; frame-ancestors "+fa)
	if strings.HasPrefix(r.URL.Path, "/api/") {
		h.Set("Cache-Control", "no-store")
		// Mutations must come from our own page (CSRF belt-and-braces on top
		// of the JSON content type that already forces a CORS preflight).
		if r.Method != http.MethodGet && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			writeErr(w, 415, "application/json required")
			return
		}
	}
	start := time.Now()
	sw := &statusWriter{ResponseWriter: w, code: 200}
	s.mux.ServeHTTP(sw, r)
	if !strings.HasPrefix(r.URL.Path, "/api/suggest") && r.URL.Path != "/healthz" {
		log.Printf("%s %s %d %s", r.Method, r.URL.Path, sw.code, time.Since(start).Round(time.Microsecond))
	}
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(c int) { w.code = c; w.ResponseWriter.WriteHeader(c) }

// displayName is the name shown on the message preview. It is cosmetic only:
// the app has one draft and no notion of users. AUTHOR_NAME wins; otherwise
// whatever the forward-auth proxy passed along (absent on an IP bypass).
func (s *Server) displayName(r *http.Request) string {
	if s.cfg.AuthorName != "" {
		return s.cfg.AuthorName
	}
	if n := strings.TrimSpace(r.Header.Get("Remote-Name")); n != "" {
		return n
	}
	return strings.TrimSpace(r.Header.Get("Remote-User"))
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func readJSONBody(w http.ResponseWriter, r *http.Request, v any, max int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, max)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeErr(w, 400, "bad json: "+err.Error())
		return false
	}
	return true
}

func (s *Server) handleInit(w http.ResponseWriter, r *http.Request) {
	team := s.ws.Status().Team
	if team == "" {
		team = s.cfg.FallbackTeam
	}
	writeJSON(w, 200, map[string]any{
		"name": s.displayName(r), "team": team,
		"anniversary": map[string]string{"at": s.cfg.AnniversaryAt, "tz": s.cfg.AnniversaryTZ},
		"status":      s.ws.Status(),
		"limits":      map[string]int{"soft": 4000, "hard": 40000},
	})
}

func (s *Server) handleSuggest(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 50 {
		limit = 8
	}
	switch r.URL.Query().Get("type") {
	case "emoji":
		writeJSON(w, 200, map[string]any{"items": s.ws.SearchEmoji(q, limit)})
	case "channel":
		writeJSON(w, 200, map[string]any{"items": s.ws.SearchChannels(r.Context(), q, limit)})
	case "user":
		writeJSON(w, 200, map[string]any{"items": s.ws.SearchUsers(r.Context(), q, limit)})
	default:
		writeErr(w, 400, "type must be emoji, channel or user")
	}
}

type resolveReq struct {
	Emoji    []string `json:"emoji"`
	Channels []string `json:"channels"`
	UserIDs  []string `json:"userIds"`
	Names    []string `json:"userNames"`
}

type userOut struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Real    string `json:"real,omitempty"`
	Avatar  string `json:"avatar,omitempty"`
	Deleted bool   `json:"deleted,omitempty"`
	Bot     bool   `json:"bot,omitempty"`
}

func toUserOut(u User) userOut {
	return userOut{u.ID, u.Name, u.Real, u.Avatar, u.Deleted, u.Bot}
}

func (s *Server) handleResolve(w http.ResponseWriter, r *http.Request) {
	var req resolveReq
	if !readJSONBody(w, r, &req, 1<<20) {
		return
	}
	cap := func(l []string) []string {
		if len(l) > 800 {
			return l[:800]
		}
		return l
	}
	req.Emoji, req.Channels, req.UserIDs, req.Names = cap(req.Emoji), cap(req.Channels), cap(req.UserIDs), cap(req.Names)
	resp := struct {
		Emoji     map[string]EmojiRes  `json:"emoji"`
		Channels  map[string]Channel   `json:"channels"`
		UsersByID map[string]userOut   `json:"usersById"`
		ByName    map[string][]userOut `json:"usersByName"`
		Pending   []string             `json:"pending,omitempty"`
		Ready     map[string]bool      `json:"ready"`
	}{map[string]EmojiRes{}, map[string]Channel{}, map[string]userOut{}, map[string][]userOut{}, nil, map[string]bool{}}

	missed := false
	for _, n := range req.Emoji {
		if e, ok := s.ws.ResolveEmoji(n); ok {
			resp.Emoji[strings.ToLower(n)] = e
		} else {
			missed = true
		}
	}
	if missed {
		s.ws.NoteEmojiMiss()
	}
	for _, n := range req.Channels {
		if c, ok := s.ws.ChannelByName(r.Context(), n); ok {
			resp.Channels[strings.ToLower(n)] = c
		}
	}
	for _, n := range req.Names {
		if us := s.ws.UsersByName(r.Context(), n); len(us) > 0 {
			if len(us) > 6 {
				us = us[:6]
			}
			out := make([]userOut, len(us))
			for i, u := range us {
				out[i] = toUserOut(u)
			}
			resp.ByName[strings.ToLower(n)] = out
		}
	}
	// IDs we have not crawled yet: fall back to users.info, but with a short
	// budget; whatever doesn't fit is reported pending and the client retries.
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	for _, id := range req.UserIDs {
		if u, ok := s.ws.FetchUser(ctx, id); ok {
			resp.UsersByID[id] = toUserOut(u)
		} else if ctx.Err() != nil {
			resp.Pending = append(resp.Pending, id)
		}
	}
	st := s.ws.Status()
	resp.Ready["users"], resp.Ready["channels"], resp.Ready["emoji"] = st.Users.Complete, st.Channels.Complete, st.Emoji.Complete
	writeJSON(w, 200, resp)
}

func (s *Server) handleRefresh(w http.ResponseWriter, r *http.Request) {
	what := r.URL.Query().Get("what")
	s.cooldownMu.Lock()
	until := s.cooldown[what]
	if time.Now().Before(until) {
		s.cooldownMu.Unlock()
		writeErr(w, 429, "refresh was requested recently; try again in "+time.Until(until).Round(time.Second).String())
		return
	}
	s.cooldown[what] = time.Now().Add(60 * time.Second)
	s.cooldownMu.Unlock()
	if !s.ws.Refresh(what) {
		writeErr(w, 400, "nothing to refresh (unknown resource or Slack not configured)")
		return
	}
	writeJSON(w, 202, map[string]string{"status": "refresh queued"})
}

// draftID picks the draft a request is about: ?d=<id>, else the most recently
// edited draft, else a fresh id (nothing is stored until something is typed).
func (s *Server) draftID(r *http.Request) string {
	if id := r.URL.Query().Get("d"); id != "" {
		return id
	}
	if l := s.drafts.List(); len(l) > 0 {
		return l[0].ID
	}
	return s.drafts.NewID()
}

func draftErr(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrBadID) {
		writeErr(w, 400, "bad draft id")
		return
	}
	writeErr(w, 500, err.Error())
}

type draftOut struct {
	Draft
	ID string `json:"id"`
}

func (s *Server) handleListDrafts(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"drafts": s.drafts.List()})
}

func (s *Server) handleNewDraft(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]string{"id": s.drafts.NewID()})
}

func (s *Server) handleDeleteDraft(w http.ResponseWriter, r *http.Request) {
	switch err := s.drafts.Delete(r.PathValue("id")); {
	case errors.Is(err, ErrBadID):
		writeErr(w, 400, "bad draft id")
	case err != nil:
		writeErr(w, 404, "no such draft")
	default:
		writeJSON(w, 200, map[string]string{"status": "deleted"})
	}
}

func (s *Server) handleGetDraft(w http.ResponseWriter, r *http.Request) {
	id := s.draftID(r)
	d, err := s.drafts.Get(id)
	if err != nil {
		draftErr(w, err)
		return
	}
	writeJSON(w, 200, draftOut{d, id})
}

func (s *Server) handlePutDraft(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Draft
		BaseRev int64 `json:"baseRev"`
		Force   bool  `json:"force"`
	}
	if !readJSONBody(w, r, &in, maxDraftBytes+64<<10) {
		return
	}
	id := s.draftID(r)
	d, err := s.drafts.Save(id, in.Draft, in.BaseRev, in.Force)
	switch {
	case errors.Is(err, ErrConflict):
		writeJSON(w, 409, map[string]any{"error": "conflict", "current": draftOut{d, id}})
	case err != nil:
		draftErr(w, err)
	default:
		writeJSON(w, 200, map[string]any{"id": id, "rev": d.Rev, "updatedAt": d.UpdatedAt})
	}
}

func (s *Server) handleVersions(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"versions": s.drafts.Versions(s.draftID(r))})
}

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	d, err := s.drafts.Version(s.draftID(r), r.PathValue("id"))
	if err != nil {
		writeErr(w, 404, "no such version")
		return
	}
	writeJSON(w, 200, d)
}

func (s *Server) handleRestore(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID string `json:"id"`
	}
	if !readJSONBody(w, r, &in, 4<<10) {
		return
	}
	id := s.draftID(r)
	d, err := s.drafts.Restore(id, in.ID)
	if err != nil {
		writeErr(w, 404, "no such version")
		return
	}
	writeJSON(w, 200, d)
}

/* ------------------------------ static files ------------------------------ */

func staticHandler() http.Handler {
	sub, _ := fs.Sub(webFS, "web")
	etags := map[string]string{}
	fs.WalkDir(sub, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := fs.ReadFile(sub, p)
			h := sha1.Sum(b)
			etags[p] = `"` + hex.EncodeToString(h[:8]) + `"`
		}
		return nil
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if p == "" {
			p = "index.html"
		}
		et, ok := etags[p]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", et)
		w.Header().Set("Cache-Control", "no-cache")
		if r.Header.Get("If-None-Match") == et {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		b, _ := fs.ReadFile(sub, p)
		switch path.Ext(p) {
		case ".html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
		case ".js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		case ".css":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
		case ".svg":
			w.Header().Set("Content-Type", "image/svg+xml")
		}
		w.Write(b)
	})
}

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
