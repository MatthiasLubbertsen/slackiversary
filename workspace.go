package main

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Channel struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Members int    `json:"members,omitempty"`
	Private bool   `json:"private,omitempty"`
	Topic   string `json:"topic,omitempty"`
}

type User struct {
	ID      string `json:"id"`
	Name    string `json:"name"`             // display name (what a mention pill shows)
	Real    string `json:"real,omitempty"`   // real_name
	Handle  string `json:"handle,omitempty"` // legacy username
	Avatar  string `json:"avatar,omitempty"`
	Bot     bool   `json:"bot,omitempty"`
	Deleted bool   `json:"deleted,omitempty"`

	key string // lowercase search haystack
}

func (u *User) prepare() {
	if u.Name == "" {
		u.Name = u.Real
	}
	if u.Name == "" {
		u.Name = u.Handle
	}
	u.key = strings.ToLower(u.Name + " " + u.Real + " " + u.Handle)
}

// ResStatus describes one cached resource for the status endpoint / UI.
type ResStatus struct {
	Count     int       `json:"count"`
	UpdatedAt time.Time `json:"updatedAt"`
	State     string    `json:"state"` // idle | loading | error
	Error     string    `json:"error,omitempty"`
	Complete  bool      `json:"complete"`
	Pages     int       `json:"pages,omitempty"`
}

type WorkspaceConfig struct {
	CacheDir      string
	ChannelTypes  string
	EmojiEvery    time.Duration
	ChannelsEvery time.Duration
	UsersEvery    time.Duration
}

type Workspace struct {
	cfg    WorkspaceConfig
	api    *SlackClient // nil => offline mode (standard emoji only)
	remote *Remote      // non-nil => channels/people are looked up live instead of mirrored
	std    *stdEmoji

	mu sync.RWMutex
	// team
	TeamName string
	TeamURL  string
	TeamID   string
	BotUser  string
	AuthErr  string
	// emoji
	emojiRaw   map[string]string
	emojiURL   map[string]string // alias-resolved
	emojiNames []string
	emojiSt    ResStatus
	// channels
	channels   []Channel
	chanByName map[string]*Channel
	chanSt     ResStatus
	// users
	users         []*User
	userByID      map[string]*User
	userName      map[string][]*User
	usersSt       ResStatus
	missing       map[string]time.Time // users.info negative cache
	lastEmojiMiss time.Time

	kick map[string]chan struct{}
}

func NewWorkspace(cfg WorkspaceConfig, api *SlackClient, remote ...*Remote) *Workspace {
	w := &Workspace{
		cfg: cfg, api: api, std: loadStdEmoji(),
		emojiRaw: map[string]string{}, emojiURL: map[string]string{},
		chanByName: map[string]*Channel{}, userByID: map[string]*User{}, userName: map[string][]*User{},
		missing: map[string]time.Time{},
		kick:    map[string]chan struct{}{"emoji": make(chan struct{}, 1), "channels": make(chan struct{}, 1), "users": make(chan struct{}, 1)},
	}
	if len(remote) > 0 {
		w.remote = remote[0]
	}
	w.emojiSt.State, w.chanSt.State, w.usersSt.State = "idle", "idle", "idle"
	w.loadCaches()
	return w
}

/* ---------------------------- persistence ---------------------------- */

func (w *Workspace) path(name string) string { return filepath.Join(w.cfg.CacheDir, name) }

type emojiFile struct {
	FetchedAt time.Time         `json:"fetchedAt"`
	Emoji     map[string]string `json:"emoji"`
}
type chanFile struct {
	FetchedAt time.Time `json:"fetchedAt"`
	Channels  []Channel `json:"channels"`
}
type userFile struct {
	FetchedAt time.Time `json:"fetchedAt"`
	Complete  bool      `json:"complete"`
	Cursor    string    `json:"cursor,omitempty"`
	Pages     int       `json:"pages"`
	Users     []*User   `json:"users"`
}

func (w *Workspace) loadCaches() {
	var ef emojiFile
	if readJSON(w.path("emoji.json"), &ef) == nil {
		w.setEmoji(ef.Emoji, ef.FetchedAt)
	}
	var cf chanFile
	if readJSON(w.path("channels.json"), &cf) == nil {
		w.setChannels(cf.Channels, cf.FetchedAt)
	}
	if uf, err := readUsersFile(w.path("users.json.gz")); err == nil {
		w.setUsers(uf.Users, uf.FetchedAt, uf.Complete, uf.Pages)
	}
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func readUsersFile(path string) (*userFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	var uf userFile
	if err := json.NewDecoder(gz).Decode(&uf); err != nil {
		return nil, err
	}
	return &uf, nil
}

func writeUsersFile(path string, uf *userFile) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(tmp)
	err = json.NewEncoder(gz).Encode(uf)
	if cerr := gz.Close(); err == nil {
		err = cerr
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}

/* ------------------------------- setters ------------------------------ */

func (w *Workspace) setEmoji(raw map[string]string, at time.Time) {
	resolved := make(map[string]string, len(raw))
	for name, v := range raw {
		cur, hops := v, 0
		for strings.HasPrefix(cur, "alias:") && hops < 6 {
			cur = raw[strings.TrimPrefix(cur, "alias:")]
			hops++
		}
		if cur != "" && !strings.HasPrefix(cur, "alias:") {
			resolved[name] = cur
		}
	}
	names := make([]string, 0, len(resolved))
	for n := range resolved {
		names = append(names, n)
	}
	sort.Strings(names)
	w.mu.Lock()
	w.emojiRaw, w.emojiURL, w.emojiNames = raw, resolved, names
	w.emojiSt.Count, w.emojiSt.UpdatedAt, w.emojiSt.Complete = len(names), at, true
	w.mu.Unlock()
}

func (w *Workspace) setChannels(cs []Channel, at time.Time) {
	by := make(map[string]*Channel, len(cs))
	sorted := append([]Channel(nil), cs...)
	for i := range sorted {
		by[strings.ToLower(sorted[i].Name)] = &sorted[i]
	}
	w.mu.Lock()
	w.channels, w.chanByName = sorted, by
	w.chanSt.Count, w.chanSt.UpdatedAt, w.chanSt.Complete = len(sorted), at, true
	w.mu.Unlock()
}

func (w *Workspace) setUsers(us []*User, at time.Time, complete bool, pages int) {
	byID := make(map[string]*User, len(us))
	byName := make(map[string][]*User, len(us))
	for _, u := range us {
		u.prepare()
		byID[u.ID] = u
		if u.Deleted {
			continue
		}
		for _, n := range []string{u.Name, u.Handle, u.Real} {
			n = strings.ToLower(strings.TrimSpace(n))
			if n == "" {
				continue
			}
			l := byName[n]
			if len(l) == 0 || l[len(l)-1] != u {
				byName[n] = append(l, u)
			}
		}
	}
	w.mu.Lock()
	w.users, w.userByID, w.userName = us, byID, byName
	w.usersSt.Count, w.usersSt.UpdatedAt, w.usersSt.Complete, w.usersSt.Pages = len(us), at, complete, pages
	w.mu.Unlock()
}

/* ------------------------------ refreshing ----------------------------- */

func (w *Workspace) setState(st *ResStatus, state string, err error) {
	w.mu.Lock()
	st.State = state
	if err != nil {
		st.Error = err.Error()
	} else {
		st.Error = ""
	}
	w.mu.Unlock()
}

func (w *Workspace) authTest(ctx context.Context) {
	var r struct {
		Team   string `json:"team"`
		TeamID string `json:"team_id"`
		URL    string `json:"url"`
		UserID string `json:"user_id"`
	}
	err := w.api.Call(ctx, "auth.test", nil, &r)
	w.mu.Lock()
	defer w.mu.Unlock()
	if err != nil {
		w.AuthErr = err.Error()
		return
	}
	w.AuthErr = ""
	w.TeamName, w.TeamID, w.TeamURL, w.BotUser = r.Team, r.TeamID, strings.TrimRight(r.URL, "/"), r.UserID
}

func (w *Workspace) refreshEmoji(ctx context.Context) {
	w.setState(&w.emojiSt, "loading", nil)
	var r struct {
		Emoji map[string]string `json:"emoji"`
	}
	if err := w.api.Call(ctx, "emoji.list", nil, &r); err != nil {
		log.Printf("emoji refresh: %v", err)
		w.setState(&w.emojiSt, "error", err)
		return
	}
	w.setEmoji(r.Emoji, time.Now())
	_ = writeJSONAtomic(w.path("emoji.json"), emojiFile{FetchedAt: time.Now(), Emoji: r.Emoji})
	w.setState(&w.emojiSt, "idle", nil)
	log.Printf("emoji: %d custom emoji cached", len(r.Emoji))
}

func (w *Workspace) refreshChannels(ctx context.Context) {
	w.setState(&w.chanSt, "loading", nil)
	var all []Channel
	cursor := ""
	for page := 1; ; page++ {
		p := url.Values{"limit": {"1000"}, "exclude_archived": {"true"}, "types": {w.cfg.ChannelTypes}}
		if cursor != "" {
			p.Set("cursor", cursor)
		}
		var r struct {
			Channels []struct {
				ID         string `json:"id"`
				Name       string `json:"name"`
				NumMembers int    `json:"num_members"`
				IsPrivate  bool   `json:"is_private"`
				Topic      struct {
					Value string `json:"value"`
				} `json:"topic"`
			} `json:"channels"`
			Meta struct {
				Next string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		if err := w.api.Call(ctx, "conversations.list", p, &r); err != nil {
			log.Printf("channels refresh: %v", err)
			w.setState(&w.chanSt, "error", err)
			return
		}
		for _, c := range r.Channels {
			t := c.Topic.Value
			if len(t) > 140 {
				t = t[:140]
			}
			all = append(all, Channel{ID: c.ID, Name: c.Name, Members: c.NumMembers, Private: c.IsPrivate, Topic: t})
		}
		w.mu.Lock()
		w.chanSt.Pages = page
		w.mu.Unlock()
		if cursor = r.Meta.Next; cursor == "" {
			break
		}
	}
	w.setChannels(all, time.Now())
	_ = writeJSONAtomic(w.path("channels.json"), chanFile{FetchedAt: time.Now(), Channels: all})
	w.setState(&w.chanSt, "idle", nil)
	log.Printf("channels: %d cached", len(all))
}

// refreshUsers crawls users.list page by page. A huge workspace means tens of
// thousands of users, so: pace by the client's limiter, publish partial
// results as soon as there is nothing better to serve (autocomplete works
// within seconds of first boot), persist the cursor so a restart resumes
// instead of starting over, and only swap in the finished index when done.
func (w *Workspace) refreshUsers(ctx context.Context, resume bool) {
	w.setState(&w.usersSt, "loading", nil)
	var acc []*User
	seen := map[string]int{}
	cursor, pages := "", 0
	if resume {
		if uf, err := readUsersFile(w.path("users.json.gz")); err == nil && !uf.Complete && uf.Cursor != "" {
			acc, cursor, pages = uf.Users, uf.Cursor, uf.Pages
			for i, u := range acc {
				seen[u.ID] = i
			}
			log.Printf("users: resuming crawl at page %d with %d users", pages+1, len(acc))
		}
	}
	hadComplete := func() bool {
		w.mu.RLock()
		defer w.mu.RUnlock()
		return w.usersSt.Complete && len(w.users) > 0 && cursor == "" && pages == 0
	}()
	for {
		p := url.Values{"limit": {"1000"}}
		if cursor != "" {
			p.Set("cursor", cursor)
		}
		var r struct {
			Members []struct {
				ID       string `json:"id"`
				Name     string `json:"name"`
				RealName string `json:"real_name"`
				Deleted  bool   `json:"deleted"`
				IsBot    bool   `json:"is_bot"`
				Profile  struct {
					Display string `json:"display_name"`
					Real    string `json:"real_name"`
					Image   string `json:"image_24"`
				} `json:"profile"`
			} `json:"members"`
			Meta struct {
				Next string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		err := w.api.Call(ctx, "users.list", p, &r)
		var se *SlackError
		if errors.As(err, &se) && se.Code == "invalid_cursor" && cursor != "" {
			log.Printf("users: cursor expired, restarting crawl")
			acc, seen, cursor, pages = nil, map[string]int{}, "", 0
			continue
		}
		if err != nil {
			log.Printf("users refresh: %v", err)
			w.setState(&w.usersSt, "error", err)
			// keep partial progress on disk so we can resume
			_ = writeUsersFile(w.path("users.json.gz"), &userFile{FetchedAt: time.Now(), Cursor: cursor, Pages: pages, Users: acc})
			return
		}
		for _, m := range r.Members {
			real := m.Profile.Real
			if real == "" {
				real = m.RealName
			}
			u := &User{ID: m.ID, Name: m.Profile.Display, Real: real, Handle: m.Name, Avatar: m.Profile.Image, Bot: m.IsBot, Deleted: m.Deleted}
			if i, ok := seen[u.ID]; ok {
				acc[i] = u
			} else {
				seen[u.ID] = len(acc)
				acc = append(acc, u)
			}
		}
		pages++
		cursor = r.Meta.Next
		done := cursor == ""
		if !hadComplete || done {
			// Rebuild the live index from a copy so the crawler can keep appending.
			snap := append([]*User(nil), acc...)
			w.setUsers(snap, time.Now(), done, pages)
		} else {
			w.mu.Lock()
			w.usersSt.Pages = pages
			w.mu.Unlock()
		}
		if done || pages%5 == 0 {
			_ = writeUsersFile(w.path("users.json.gz"), &userFile{FetchedAt: time.Now(), Complete: done, Cursor: cursor, Pages: pages, Users: acc})
		}
		if done {
			break
		}
	}
	w.setState(&w.usersSt, "idle", nil)
	log.Printf("users: %d cached (%d pages)", len(acc), pages)
}

// Run starts the background refreshers. Stale or missing caches refresh
// immediately; fresh ones are served from disk until their interval passes.
func (w *Workspace) Run(ctx context.Context) {
	if w.api == nil {
		return
	}
	go func() {
		w.authTest(ctx)
		if w.AuthErr != "" {
			log.Printf("slack auth.test failed: %s", w.AuthErr)
		} else {
			log.Printf("slack: connected to %q", w.TeamName)
		}
	}()
	go w.loop(ctx, "emoji", w.cfg.EmojiEvery, func() time.Time { return w.emojiSt.UpdatedAt }, w.refreshEmoji)
	if w.remote != nil {
		return // channels and people are looked up live; nothing to mirror
	}
	go w.loop(ctx, "channels", w.cfg.ChannelsEvery, func() time.Time { return w.chanSt.UpdatedAt }, w.refreshChannels)
	go w.loop(ctx, "users", w.cfg.UsersEvery, func() time.Time {
		if !w.usersSt.Complete {
			return time.Time{}
		}
		return w.usersSt.UpdatedAt // zeroed by a manual refresh
	}, func(ctx context.Context) { w.refreshUsers(ctx, true) })
}

func (w *Workspace) loop(ctx context.Context, name string, every time.Duration, last func() time.Time, fn func(context.Context)) {
	for {
		w.mu.RLock()
		at := last()
		w.mu.RUnlock()
		wait := time.Until(at.Add(every))
		if at.IsZero() || wait <= 0 {
			fn(ctx)
			// after an error, back off instead of hammering
			w.mu.RLock()
			failed := map[string]string{"emoji": w.emojiSt.Error, "channels": w.chanSt.Error, "users": w.usersSt.Error}[name] != ""
			w.mu.RUnlock()
			if failed {
				wait = 2 * time.Minute
			} else {
				wait = every
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-w.kick[name]:
			// manual refresh: loop around; zero the timestamp so fn runs
			w.mu.Lock()
			switch name {
			case "emoji":
				w.emojiSt.UpdatedAt = time.Time{}
			case "channels":
				w.chanSt.UpdatedAt = time.Time{}
			case "users":
				w.usersSt.UpdatedAt = time.Time{}
			}
			w.mu.Unlock()
		case <-time.After(wait):
		}
	}
}

// Refresh asks a background loop to refresh now (non-blocking, coalesced).
func (w *Workspace) Refresh(what string) bool {
	ch, ok := w.kick[what]
	if !ok || w.api == nil {
		return false
	}
	select {
	case ch <- struct{}{}:
	default:
	}
	return true
}

/* -------------------------------- lookups ------------------------------ */

type EmojiHit struct {
	Name   string `json:"name"`
	URL    string `json:"url,omitempty"`  // custom emoji image
	Char   string `json:"char,omitempty"` // standard emoji
	Custom bool   `json:"custom"`
}

// matchScore: lower is better, -1 = no match. Slack-ish: prefix beats word-start beats substring.
func matchScore(name, q string) int {
	if q == "" {
		return 3
	}
	switch {
	case name == q:
		return 0
	case strings.HasPrefix(name, q):
		return 1
	}
	if i := strings.Index(name, q); i >= 0 {
		if name[i-1] == '_' || name[i-1] == '-' || name[i-1] == '.' || name[i-1] == ' ' {
			return 2
		}
		return 3
	}
	return -1
}

func (w *Workspace) SearchEmoji(q string, limit int) []EmojiHit {
	q = strings.ToLower(strings.TrimSpace(q))
	type cand struct {
		h     EmojiHit
		score int
		order int
	}
	var cands []cand
	w.mu.RLock()
	for i, n := range w.emojiNames {
		if s := matchScore(n, q); s >= 0 {
			cands = append(cands, cand{EmojiHit{Name: n, URL: w.emojiURL[n], Custom: true}, s, i})
		}
	}
	for i, n := range w.std.order {
		if _, dup := w.emojiURL[n]; dup {
			continue // custom overrides standard
		}
		if s := matchScore(n, q); s >= 0 {
			cands = append(cands, cand{EmojiHit{Name: n, Char: w.std.chars[n]}, s, 1_000_000 + i})
		}
	}
	w.mu.RUnlock()
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if a.score != b.score {
			return a.score < b.score
		}
		if len(a.h.Name) != len(b.h.Name) && a.score <= 2 {
			return len(a.h.Name) < len(b.h.Name)
		}
		return a.order < b.order
	})
	if limit <= 0 || limit > len(cands) {
		limit = len(cands)
	}
	out := make([]EmojiHit, limit)
	for i := 0; i < limit; i++ {
		out[i] = cands[i].h
	}
	return out
}

type EmojiRes struct {
	Char string   `json:"c,omitempty"`
	URL  string   `json:"u,omitempty"`
	Skin []string `json:"s,omitempty"` // tone 2..6 variants of Char
}

func (w *Workspace) ResolveEmoji(name string) (EmojiRes, bool) {
	name = strings.ToLower(name)
	w.mu.RLock()
	defer w.mu.RUnlock()
	if u, ok := w.emojiURL[name]; ok {
		return EmojiRes{URL: u}, true
	}
	if c, ok := w.std.chars[name]; ok {
		return EmojiRes{Char: c, Skin: w.std.skin[name]}, true
	}
	if isSkinTone(name) {
		return EmojiRes{}, true
	}
	return EmojiRes{}, false
}

// NoteEmojiMiss triggers a (rate-limited) emoji refresh when the user types a
// shortcode we don't know: they may have just uploaded it.
func (w *Workspace) NoteEmojiMiss() {
	w.mu.Lock()
	ok := time.Since(w.lastEmojiMiss) > 5*time.Minute && time.Since(w.emojiSt.UpdatedAt) > 2*time.Minute
	if ok {
		w.lastEmojiMiss = time.Now()
	}
	w.mu.Unlock()
	if ok {
		w.Refresh("emoji")
	}
}

func (w *Workspace) SearchChannels(ctx context.Context, q string, limit int) []Channel {
	if w.remote != nil {
		cs, err := w.remote.SearchChannels(ctx, q, limit)
		if err != nil {
			log.Printf("directory: channel search %q: %v", q, err)
		}
		return cs
	}
	q = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(q), "#"))
	type cand struct {
		c Channel
		s int
	}
	var cands []cand
	w.mu.RLock()
	for _, c := range w.channels {
		if s := matchScore(strings.ToLower(c.Name), q); s >= 0 {
			cands = append(cands, cand{c, s})
		}
	}
	w.mu.RUnlock()
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if a.s != b.s {
			return a.s < b.s
		}
		if a.c.Members != b.c.Members {
			return a.c.Members > b.c.Members // the busy channel is probably the one you meant
		}
		return a.c.Name < b.c.Name
	})
	if limit <= 0 || limit > len(cands) {
		limit = len(cands)
	}
	out := make([]Channel, limit)
	for i := range out {
		out[i] = cands[i].c
	}
	return out
}

func (w *Workspace) ChannelByName(ctx context.Context, name string) (Channel, bool) {
	if w.remote != nil {
		return w.remote.ChannelByName(ctx, name)
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	if c, ok := w.chanByName[strings.ToLower(name)]; ok {
		return *c, true
	}
	return Channel{}, false
}

func (w *Workspace) SearchUsers(ctx context.Context, q string, limit int) []User {
	if w.remote != nil {
		us, err := w.remote.SearchUsers(ctx, q, limit)
		if err != nil {
			log.Printf("directory: user search %q: %v", q, err)
		}
		return us
	}
	q = strings.ToLower(strings.TrimLeft(q, "@ ")) // keep trailing spaces: "jolly j" is a real query
	type cand struct {
		u *User
		s int
	}
	var cands []cand
	w.mu.RLock()
	for _, u := range w.users {
		if u.Deleted {
			continue
		}
		if q == "" {
			continue
		}
		s := matchScore(strings.ToLower(u.Name), q)
		if s < 0 {
			if s2 := matchScore(u.key, q); s2 >= 0 {
				s = s2 + 2 // matched real name / handle only
			}
		}
		if s >= 0 {
			cands = append(cands, cand{u, s})
		}
	}
	w.mu.RUnlock()
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if a.s != b.s {
			return a.s < b.s
		}
		if len(a.u.Name) != len(b.u.Name) {
			return len(a.u.Name) < len(b.u.Name)
		}
		return a.u.Name < b.u.Name
	})
	if limit <= 0 || limit > len(cands) {
		limit = len(cands)
	}
	out := make([]User, limit)
	for i := range out {
		out[i] = *cands[i].u
	}
	return out
}

func (w *Workspace) UserByID(id string) (User, bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if u, ok := w.userByID[id]; ok {
		return *u, true
	}
	return User{}, false
}

func (w *Workspace) UsersByName(ctx context.Context, name string) []User {
	if w.remote != nil {
		return w.remote.UsersByName(ctx, name)
	}
	name = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(name), "@"))
	w.mu.RLock()
	defer w.mu.RUnlock()
	l := w.userName[name]
	out := make([]User, len(l))
	for i, u := range l {
		out[i] = *u
	}
	return out
}

// FetchUser resolves a user ID we have not crawled yet (new user, or the crawl
// is still running) with a single users.info call, negative-cached for 10 min.
func (w *Workspace) FetchUser(ctx context.Context, id string) (User, bool) {
	if u, ok := w.UserByID(id); ok {
		return u, true
	}
	if w.api == nil {
		return User{}, false
	}
	w.mu.RLock()
	t, miss := w.missing[id]
	w.mu.RUnlock()
	if miss && time.Since(t) < 10*time.Minute {
		return User{}, false
	}
	var r struct {
		User struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			RealName string `json:"real_name"`
			Deleted  bool   `json:"deleted"`
			IsBot    bool   `json:"is_bot"`
			Profile  struct {
				Display string `json:"display_name"`
				Real    string `json:"real_name"`
				Image   string `json:"image_24"`
			} `json:"profile"`
		} `json:"user"`
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := w.api.Call(cctx, "users.info", url.Values{"user": {id}}, &r); err != nil {
		w.mu.Lock()
		w.missing[id] = time.Now()
		w.mu.Unlock()
		return User{}, false
	}
	real := r.User.Profile.Real
	if real == "" {
		real = r.User.RealName
	}
	u := &User{ID: r.User.ID, Name: r.User.Profile.Display, Real: real, Handle: r.User.Name, Avatar: r.User.Profile.Image, Bot: r.User.IsBot, Deleted: r.User.Deleted}
	u.prepare()
	w.mu.Lock()
	w.userByID[u.ID] = u // by ID only; the crawl owns the name index
	w.mu.Unlock()
	return *u, true
}

type Status struct {
	Configured bool          `json:"configured"`
	Team       string        `json:"team,omitempty"`
	TeamURL    string        `json:"teamUrl,omitempty"`
	AuthError  string        `json:"authError,omitempty"`
	Emoji      ResStatus     `json:"emoji"`
	Channels   ResStatus     `json:"channels"`
	Users      ResStatus     `json:"users"`
	Standard   int           `json:"standardEmoji"`
	Directory  *RemoteStatus `json:"directory,omitempty"` // set when channels/people are looked up live
}

func (w *Workspace) Status() Status {
	var rs *RemoteStatus
	if w.remote != nil {
		x := w.remote.Status()
		rs = &x
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	return Status{Directory: rs,
		Configured: w.api != nil, Team: w.TeamName, TeamURL: w.TeamURL, AuthError: w.AuthErr,
		Emoji: w.emojiSt, Channels: w.chanSt, Users: w.usersSt, Standard: len(w.std.order),
	}
}

func itoa(n int) string { return strconv.Itoa(n) }
