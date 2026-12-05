package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SlackClient is a deliberately boring Web API client whose only clever part
// is politeness: every method gets its own pacing slot (so we stay under
// Slack's per-method tier limits instead of discovering them via 429s), a 429
// pushes that method's slot out by Retry-After, and transient failures retry
// with jittered backoff.
type SlackClient struct {
	base  string
	token string
	hc    *http.Client

	mu    sync.Mutex
	slots map[string]time.Time // method -> earliest time of the next call

	// Intervals can be overridden in tests.
	intervals map[string]time.Duration
	sleep     func(ctx context.Context, d time.Duration) error
	maxTries  int
}

// SlackError is returned for ok:false responses.
type SlackError struct {
	Method string
	Code   string
	Needed string
}

func (e *SlackError) Error() string {
	if e.Needed != "" {
		return fmt.Sprintf("slack %s: %s (needs scope %q)", e.Method, e.Code, e.Needed)
	}
	return fmt.Sprintf("slack %s: %s", e.Method, e.Code)
}

// RateLimitedError is surfaced if we still get 429s after our retries.
type RateLimitedError struct {
	Method string
	After  time.Duration
}

func (e *RateLimitedError) Error() string {
	return fmt.Sprintf("slack %s: rate limited, retry in %s", e.Method, e.After.Round(time.Second))
}

func NewSlackClient(base, token string) *SlackClient {
	return &SlackClient{
		base:  strings.TrimRight(base, "/"),
		token: token,
		hc:    &http.Client{Timeout: 60 * time.Second},
		slots: map[string]time.Time{},
		// Slack tiers: T2 ~20/min, T3 ~50/min, T4 ~100/min. Spacing a bit
		// wider than the nominal rate keeps us clear of burst accounting.
		intervals: map[string]time.Duration{
			"emoji.list":         3100 * time.Millisecond,
			"conversations.list": 3100 * time.Millisecond,
			"users.list":         3100 * time.Millisecond,
			"users.info":         650 * time.Millisecond,
			"auth.test":          1200 * time.Millisecond,
		},
		sleep:    sleepCtx,
		maxTries: 6,
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// reserve books the next slot for a method and returns how long to wait for it.
func (c *SlackClient) reserve(method string) time.Duration {
	iv, ok := c.intervals[method]
	if !ok {
		iv = 1300 * time.Millisecond
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	slot := c.slots[method]
	if slot.Before(now) {
		slot = now
	}
	c.slots[method] = slot.Add(iv)
	return slot.Sub(now)
}

// penalize pushes a method's next slot out (after a 429).
func (c *SlackClient) penalize(method string, d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	until := time.Now().Add(d)
	if c.slots[method].Before(until) {
		c.slots[method] = until
	}
}

// Call invokes a Web API method and decodes the JSON response into out.
func (c *SlackClient) Call(ctx context.Context, method string, params url.Values, out any) error {
	var lastErr error
	backoff := time.Second
	for attempt := 1; attempt <= c.maxTries; attempt++ {
		if err := c.sleep(ctx, c.reserve(method)); err != nil {
			return err
		}
		retryAfter, err := c.once(ctx, method, params, out)
		if err == nil {
			return nil
		}
		lastErr = err
		var rl *RateLimitedError
		var se *SlackError
		switch {
		case errors.As(err, &rl):
			log.Printf("slack: %s rate limited, waiting %s (attempt %d/%d)", method, retryAfter, attempt, c.maxTries)
			c.penalize(method, retryAfter)
		case errors.As(err, &se):
			return err // permanent: bad token, missing scope, ...
		case ctx.Err() != nil:
			return ctx.Err()
		default: // network / 5xx
			d := backoff + time.Duration(rand.Int63n(int64(backoff/2)+1))
			log.Printf("slack: %s failed (%v), retrying in %s", method, err, d.Round(time.Millisecond))
			if err := c.sleep(ctx, d); err != nil {
				return err
			}
			backoff *= 2
		}
	}
	return lastErr
}

func (c *SlackClient) once(ctx context.Context, method string, params url.Values, out any) (time.Duration, error) {
	if params == nil {
		params = url.Values{}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/"+method, strings.NewReader(params.Encode()))
	if err != nil {
		return 0, &SlackError{Method: method, Code: "bad_request"}
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "slackiversary/1.0")
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	if err != nil {
		return 0, err
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		secs, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		if secs <= 0 {
			secs = 30
		}
		d := time.Duration(secs) * time.Second
		return d, &RateLimitedError{Method: method, After: d}
	}
	if resp.StatusCode >= 500 {
		return 0, fmt.Errorf("http %d", resp.StatusCode)
	}
	var head struct {
		OK       bool   `json:"ok"`
		Error    string `json:"error"`
		Needed   string `json:"needed"`
		Provided string `json:"provided"`
	}
	if err := json.Unmarshal(body, &head); err != nil {
		return 0, fmt.Errorf("decode %s: %w", method, err)
	}
	if !head.OK {
		if head.Error == "ratelimited" || head.Error == "rate_limited" {
			return 30 * time.Second, &RateLimitedError{Method: method, After: 30 * time.Second}
		}
		return 0, &SlackError{Method: method, Code: head.Error, Needed: head.Needed}
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			return 0, fmt.Errorf("decode %s: %w", method, err)
		}
	}
	return 0, nil
}
