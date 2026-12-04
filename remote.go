package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// Remote is an on-demand directory for channels and people, for workspaces so
// big (100k channels, 100k+ people) that mirroring them locally is a waste.
// It speaks the small public lookup API that flaron (https://flaron.halceon.dev)
// exposes:
//
//	GET /channels/search?q=  -> {"data":[{"id","name",...}]}
//	GET /users/search?q=     -> {"data":[{"id","name","real_name","display_name"}]}
//
// Only those two search endpoints are used. In particular /user/{id} is never
// called: it returns identity-verification fields nobody needs for a mention.
//
// Politeness / resilience: results are cached (TTL + size cap), identical
// in-flight queries share one request, concurrency is bounded, and after a
// run of failures a short circuit breaker stops us hammering a service that
// is down. Autocomplete then just returns nothing instead of hanging.
type Remote struct {
	base string
	hc   *http.Client
	ttl  time.Duration

	sem chan struct{}

	mu       sync.Mutex
	cache    map[string]cacheEntry
	inflight map[string]*call
	fails    int
	openTill time.Time
	lastErr  string
	requests int
	hits     int
}

type cacheEntry struct {
	at  time.Time
	val any
}

type call struct {
	done chan struct{}
	val  any
	err  error
}

func NewRemote(base string) *Remote {
	return &Remote{
		base:     strings.TrimRight(base, "/"),
		hc:       &http.Client{Timeout: 5 * time.Second},
		ttl:      10 * time.Minute,
		sem:      make(chan struct{}, 6),
		cache:    map[string]cacheEntry{},
		inflight: map[string]*call{},
	}
}

func (r *Remote) Host() string {
	if u, err := url.Parse(r.base); err == nil {
		return u.Host
	}
	return r.base
}

type RemoteStatus struct {
	Host     string `json:"host"`
	Error    string `json:"error,omitempty"`
	Requests int    `json:"requests"`
	CacheHit int    `json:"cacheHits"`
	Open     bool   `json:"circuitOpen"`
}

func (r *Remote) Status() RemoteStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return RemoteStatus{Host: r.Host(), Error: r.lastErr, Requests: r.requests, CacheHit: r.hits, Open: time.Now().Before(r.openTill)}
}

// do runs fn once per key at a time, caching successful results.
func (r *Remote) do(ctx context.Context, key string, fn func(context.Context) (any, error)) (any, error) {
	r.mu.Lock()
	if e, ok := r.cache[key]; ok && time.Since(e.at) < r.ttl {
		r.hits++
		r.mu.Unlock()
		return e.val, nil
	}
	if time.Now().Before(r.openTill) {
		r.mu.Unlock()
		return nil, fmt.Errorf("directory temporarily unavailable: %s", r.lastErr)
	}
	if c, ok := r.inflight[key]; ok {
		r.mu.Unlock()
		select {
		case <-c.done:
			return c.val, c.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	c := &call{done: make(chan struct{})}
	r.inflight[key] = c
	r.mu.Unlock()

	// The shared request must not die with the first caller's context.
	go func() {
		rctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		select {
		case r.sem <- struct{}{}:
			defer func() { <-r.sem }()
			r.mu.Lock()
			r.requests++
			r.mu.Unlock()
			c.val, c.err = fn(rctx)
		case <-rctx.Done():
			c.err = rctx.Err()
		}
		r.mu.Lock()
		delete(r.inflight, key)
		if c.err == nil {
			r.fails, r.lastErr = 0, ""
			if len(r.cache) > 5000 { // crude cap: drop everything older than half the TTL, else all
				for k, e := range r.cache {
					if time.Since(e.at) > r.ttl/2 {
						delete(r.cache, k)
					}
				}
				if len(r.cache) > 5000 {
					r.cache = map[string]cacheEntry{}
				}
			}
			r.cache[key] = cacheEntry{time.Now(), c.val}
		} else {
			r.fails++
			r.lastErr = c.err.Error()
			if r.fails >= 5 {
				r.openTill = time.Now().Add(30 * time.Second)
				r.fails = 0
			}
		}
		r.mu.Unlock()
		close(c.done)
	}()
	select {
	case <-c.done:
		return c.val, c.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (r *Remote) get(ctx context.Context, path string, q url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.base+path+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "slackiversary/1.0")
	resp, err := r.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("directory http %d", resp.StatusCode)
	}
	return json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 8<<20)).Decode(out)
}

func (r *Remote) rawChannels(ctx context.Context, q string) ([]Channel, error) {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return nil, nil
	}
	v, err := r.do(ctx, "c:"+q, func(ctx context.Context) (any, error) {
		var out struct {
			Data []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"data"`
		}
		if err := r.get(ctx, "/channels/search", url.Values{"q": {q}}, &out); err != nil {
			return nil, err
		}
		cs := make([]Channel, 0, len(out.Data))
		for _, c := range out.Data {
			if c.ID != "" && c.Name != "" {
				cs = append(cs, Channel{ID: c.ID, Name: c.Name})
			}
		}
		return cs, nil
	})
	if err != nil {
		return nil, err
	}
	return v.([]Channel), nil
}

func (r *Remote) SearchChannels(ctx context.Context, q string, limit int) ([]Channel, error) {
	q = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(q), "#"))
	cs, err := r.rawChannels(ctx, q)
	if err != nil {
		return nil, err
	}
	type cand struct {
		c Channel
		s int
	}
	var cands []cand
	for _, c := range cs {
		n := strings.ToLower(c.Name)
		s := matchScore(n, q)
		if s < 0 {
			s = 4 // the service matched it some other way (fuzzy); keep, but last
		}
		if strings.HasPrefix(n, "archived-") {
			s += 10 // renamed leftovers of old channels are rarely what you mean
		}
		cands = append(cands, cand{c, s})
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].s != cands[j].s {
			return cands[i].s < cands[j].s
		}
		return len(cands[i].c.Name) < len(cands[j].c.Name)
	})
	if limit <= 0 || limit > len(cands) {
		limit = len(cands)
	}
	out := make([]Channel, limit)
	for i := range out {
		out[i] = cands[i].c
	}
	return out, nil
}

func (r *Remote) ChannelByName(ctx context.Context, name string) (Channel, bool) {
	name = strings.ToLower(strings.TrimPrefix(name, "#"))
	cs, err := r.rawChannels(ctx, name)
	if err != nil {
		return Channel{}, false
	}
	for _, c := range cs {
		if strings.ToLower(c.Name) == name {
			return c, true
		}
	}
	return Channel{}, false
}

func (r *Remote) rawUsers(ctx context.Context, q string) ([]User, error) {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return nil, nil
	}
	v, err := r.do(ctx, "u:"+q, func(ctx context.Context) (any, error) {
		var out struct {
			Data []struct {
				ID      string `json:"id"`
				Name    string `json:"name"`
				Real    string `json:"real_name"`
				Display string `json:"display_name"`
			} `json:"data"`
		}
		if err := r.get(ctx, "/users/search", url.Values{"q": {q}}, &out); err != nil {
			return nil, err
		}
		us := make([]User, 0, len(out.Data))
		for _, u := range out.Data {
			if u.ID == "" {
				continue
			}
			x := User{ID: u.ID, Name: u.Display, Real: u.Real, Handle: u.Name}
			x.prepare()
			us = append(us, x)
		}
		return us, nil
	})
	if err != nil {
		return nil, err
	}
	return v.([]User), nil
}

func (r *Remote) SearchUsers(ctx context.Context, q string, limit int) ([]User, error) {
	q = strings.ToLower(strings.TrimLeft(q, "@ "))
	us, err := r.rawUsers(ctx, q)
	if err != nil {
		return nil, err
	}
	type cand struct {
		u User
		s int
	}
	var cands []cand
	for _, u := range us {
		s := matchScore(strings.ToLower(u.Name), q)
		if s < 0 {
			if s2 := matchScore(u.key, q); s2 >= 0 {
				s = s2 + 2
			} else {
				s = 8
			}
		}
		cands = append(cands, cand{u, s})
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].s != cands[j].s {
			return cands[i].s < cands[j].s
		}
		return len(cands[i].u.Name) < len(cands[j].u.Name)
	})
	if limit <= 0 || limit > len(cands) {
		limit = len(cands)
	}
	out := make([]User, limit)
	for i := range out {
		out[i] = cands[i].u
	}
	return out, nil
}

// UsersByName returns people whose display name, real name or handle equals name exactly.
func (r *Remote) UsersByName(ctx context.Context, name string) []User {
	name = strings.ToLower(strings.TrimLeft(strings.TrimSpace(name), "@"))
	us, err := r.rawUsers(ctx, name)
	if err != nil {
		return nil
	}
	var out []User
	for _, u := range us {
		if strings.ToLower(u.Name) == name || strings.ToLower(u.Handle) == name || strings.ToLower(u.Real) == name {
			out = append(out, u)
		}
	}
	return out
}
