// Slackiversary: a draft editor with a live Slack-faithful preview.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func durEnv(k string, def time.Duration) time.Duration {
	if v := os.Getenv(k); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
		log.Printf("ignoring bad duration %s=%q", k, v)
	}
	return def
}

func readToken() string {
	if f := os.Getenv("SLACK_TOKEN_FILE"); f != "" { // docker/compose secrets
		if b, err := os.ReadFile(f); err == nil {
			return strings.TrimSpace(string(b))
		}
		log.Printf("cannot read SLACK_TOKEN_FILE=%s", f)
	}
	return strings.TrimSpace(os.Getenv("SLACK_TOKEN"))
}

// frameAncestors cleans FRAME_ANCESTORS into a CSP source list. Anything that
// could break out of the directive (or the header) disables framing instead.
func frameAncestors(v string) string {
	v = strings.Join(strings.Fields(v), " ")
	if strings.ContainsAny(v, ";,\r\n\"") {
		log.Printf("FRAME_ANCESTORS ignored: use origins separated by spaces, or *")
		return ""
	}
	return v
}

func main() {
	cfg := Config{
		Addr:           getenv("ADDR", ":8080"),
		DataDir:        getenv("DATA_DIR", "./data/var"),
		AnniversaryAt:  getenv("ANNIVERSARY", "12-21T15:53"),
		AnniversaryTZ:  getenv("ANNIVERSARY_TZ", "Europe/Amsterdam"),
		FallbackTeam:   getenv("WORKSPACE_NAME", "Hack Club"),
		AuthorName:     strings.TrimSpace(os.Getenv("AUTHOR_NAME")),
		FrameAncestors: frameAncestors(os.Getenv("FRAME_ANCESTORS")),
	}
	var api *SlackClient
	if tok := readToken(); tok != "" {
		api = NewSlackClient(getenv("SLACK_API_URL", "https://slack.com/api"), tok)
	} else {
		log.Printf("SLACK_TOKEN not set: running offline (standard emoji + mrkdwn only, no custom emoji/channels/mentions)")
	}
	var remote *Remote
	if u := os.Getenv("DIRECTORY_URL"); u != "" {
		remote = NewRemote(u)
		log.Printf("channels and people are looked up live via %s (nothing mirrored locally)", remote.Host())
	}
	ws := NewWorkspace(WorkspaceConfig{
		CacheDir:      filepath.Join(cfg.DataDir, "cache"),
		ChannelTypes:  getenv("SLACK_CHANNEL_TYPES", "public_channel"),
		EmojiEvery:    durEnv("REFRESH_EMOJI", 30*time.Minute),
		ChannelsEvery: durEnv("REFRESH_CHANNELS", time.Hour),
		UsersEvery:    durEnv("REFRESH_USERS", 24*time.Hour),
	}, api, remote)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ws.Run(ctx)

	drafts := NewDraftStore(filepath.Join(cfg.DataDir, "drafts"))
	drafts.SnapshotEvery = durEnv("SNAPSHOT_EVERY", 2*time.Minute)
	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           NewServer(cfg, ws, drafts),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	log.Printf("slackiversary listening on %s (data: %s)", cfg.Addr, cfg.DataDir)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
