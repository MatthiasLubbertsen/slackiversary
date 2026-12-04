// mockslack is a tiny stand-in for the Slack Web API, for development, demos
// and tests. It speaks just enough of auth.test, emoji.list, conversations.list,
// users.list and users.info to exercise Slackiversary against a "huge"
// workspace, and it enforces per-method rate limits with real 429 +
// Retry-After responses. All people, channels and emoji are fictional.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"hash/fnv"
	"log"
	"math/rand"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type user struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	RealName string `json:"real_name"`
	Deleted  bool   `json:"deleted"`
	IsBot    bool   `json:"is_bot"`
	Profile  struct {
		Display string `json:"display_name"`
		Real    string `json:"real_name"`
		Image24 string `json:"image_24"`
	} `json:"profile"`
}

type channel struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	NumMembers int    `json:"num_members"`
	IsPrivate  bool   `json:"is_private"`
	IsArchived bool   `json:"is_archived"`
	Topic      struct {
		Value string `json:"value"`
	} `json:"topic"`
}

var (
	users    []user
	channels []channel
	emoji    = map[string]string{}
	public   string

	limitPerMin = map[string]int{}
	winMu       sync.Mutex
	windows     = map[string][]time.Time{}
	calls       = map[string]int{}
	token       = "xoxb-mock-token"
)

var adjectives = strings.Fields("amber brisk calm daring eager fuzzy gentle happy icy jolly keen lucky mellow nimble odd plucky quiet rapid sunny tidy upbeat vivid witty zesty bold cosmic dusty fierce glad hazy ionic jazzy kind lunar misty neon olive pixel quirky ruby silent teal ultra velvet wild young zen")
var nouns = strings.Fields("otter falcon panda koala lynx gecko heron ibis jaguar kiwi llama moose newt owl puffin quokka raven stoat tapir urchin viper wombat yak zebra badger cobra dingo egret ferret gopher hyena iguana jackal kestrel lemur marmot narwhal ocelot pika quail robin skunk toad")
var langs = strings.Fields("python rust go js ruby swift kotlin lua c cpp zig java php haskell elixir scala dart")

func main() {
	addr := flag.String("addr", ":9100", "listen address")
	pub := flag.String("public-url", "http://localhost:9100", "URL browsers use to reach this server (emoji/avatar images)")
	nUsers := flag.Int("users", 40000, "number of generated users")
	nChans := flag.Int("channels", 3000, "number of generated channels")
	nEmoji := flag.Int("emoji", 6000, "number of generated custom emoji")
	tier2 := flag.Int("tier2", 20, "requests per minute allowed for users.list / conversations.list / emoji.list")
	flag.Parse()
	public = strings.TrimRight(*pub, "/")
	limitPerMin = map[string]int{"users.list": *tier2, "conversations.list": *tier2, "emoji.list": *tier2, "users.info": 100, "auth.test": 60}
	generate(*nUsers, *nChans, *nEmoji)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/", api)
	mux.HandleFunc("/emoji/", emojiImg)
	mux.HandleFunc("/users/search", dirUsers) // flaron-compatible lookup API (see remote.go)
	mux.HandleFunc("/channels/search", dirChannels)
	mux.HandleFunc("/avatar/", avatarImg)
	mux.HandleFunc("/_stats", func(w http.ResponseWriter, r *http.Request) {
		winMu.Lock()
		defer winMu.Unlock()
		json.NewEncoder(w).Encode(calls)
	})
	log.Printf("mockslack: %d users, %d channels, %d emoji, tier2=%d/min on %s (token %s)", len(users), len(channels), len(emoji), *tier2, *addr, token)
	log.Fatal(http.ListenAndServe(*addr, mux))
}

func hash(s string) uint32 { h := fnv.New32a(); h.Write([]byte(s)); return h.Sum32() }

func mkUser(id, display, real, handle string) user {
	u := user{ID: id, Name: handle, RealName: real}
	u.Profile.Display, u.Profile.Real = display, real
	u.Profile.Image24 = public + "/avatar/" + id + ".svg"
	return u
}

func generate(nu, nc, ne int) {
	r := rand.New(rand.NewSource(21))
	// Curated, fictional cast used by the demo; includes an ambiguous pair ("alex").
	cast := [][3]string{
		{"U0MIRA001", "mira", "Mira Chen"}, {"U0JULES01", "jules", "Jules Moreau"}, {"U0SAM0001", "sam-the-dev", "Sam Okafor"},
		{"U0PRIYA01", "priya", "Priya Raman"}, {"U0TOBIAS1", "tobias", "Tobias Lindqvist"}, {"U0NADIA01", "nadia.k", "Nadia Kowalczyk"},
		{"U0LEO0001", "leo", "Leo Marchetti"}, {"U0ALEX001", "alex", "Alex Rivera"}, {"U0ALEX002", "alex", "Alex Nakamura"},
		{"U0ZOE0001", "zoe", "Zoe Fairweather"}, {"U0KAI0001", "kai", "Kai Andersen"},
		// display names as they really look in a big community: spaces, brackets, unicode
		{"U0JOLLY01", "jolly junya", "Junya Okabe"}, {"U0PAT0001", "Pat (Skydust)", "Pat Skydust"}, {"U0KATE001", "Kate (凯特)", "Kate Wu"},
		{"U0EUAN001", "euan", "Euan Marsh"}, {"U0PIXEL01", "pixelsmith", "Ash Pixelsmith"}, {"U0JQ00001", "(Jolly) Jqseph", "Joseph Quill"},
	}
	for _, c := range cast {
		users = append(users, mkUser(c[0], c[1], c[2], strings.ReplaceAll(c[1], "-", ".")))
	}
	gone := mkUser("U0GONE001", "ghost-of-hq", "Former Member", "ghost.of.hq")
	gone.Deleted = true
	users = append(users, gone)
	bot := mkUser("U0BOT0001", "orpheus-bot", "Orpheus Bot", "orpheus.bot")
	bot.IsBot = true
	users = append(users, bot)
	seen := map[string]bool{}
	for len(users) < nu {
		a, n := adjectives[r.Intn(len(adjectives))], nouns[r.Intn(len(nouns))]
		name := fmt.Sprintf("%s-%s", a, n)
		if r.Intn(3) == 0 {
			name = fmt.Sprintf("%s%s%d", a, n, r.Intn(99))
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		id := fmt.Sprintf("U%08X", 0x1000000+len(users))
		real := strings.Title(a) + " " + strings.Title(n)
		disp := name
		if r.Intn(8) == 0 {
			disp = "" // some people never set a display name
		}
		u := mkUser(id, disp, real, name)
		u.Deleted = r.Intn(12) == 0
		users = append(users, u)
	}
	// Channels
	topics := map[string]string{"announcements": "Official Hack Club announcements", "lounge": "Hang out, say hi", "scrapbook": "Share what you built", "hq": "HQ chatter", "code": "Help with code", "ship": "Ship it!", "welcome": "Start here", "hack-night": "Weekly hack night"}
	cur := []struct {
		n string
		m int
	}{{"announcements", 41230}, {"lounge", 38800}, {"scrapbook", 30110}, {"welcome", 52000}, {"hq", 5100}, {"code", 22050}, {"ship", 18300}, {"hack-night", 2400}, {"introduce-yourself", 12000}, {"slackiversary", 310}, {"meta", 9100}}
	for i, c := range cur {
		ch := channel{ID: fmt.Sprintf("C0CUR%05d", i), Name: c.n, NumMembers: c.m}
		ch.Topic.Value = topics[c.n]
		channels = append(channels, ch)
	}
	for len(channels) < nc {
		var name string
		switch r.Intn(3) {
		case 0:
			name = fmt.Sprintf("%s-help", langs[r.Intn(len(langs))])
		case 1:
			name = fmt.Sprintf("club-%s-%d", nouns[r.Intn(len(nouns))], r.Intn(9000))
		default:
			name = fmt.Sprintf("%s-%s-%d", adjectives[r.Intn(len(adjectives))], nouns[r.Intn(len(nouns))], r.Intn(900))
		}
		if seen["#"+name] {
			continue
		}
		seen["#"+name] = true
		channels = append(channels, channel{ID: fmt.Sprintf("C%09X", 0x2000000+len(channels)), Name: name, NumMembers: 1 + r.Intn(800), IsArchived: r.Intn(15) == 0})
	}
	// Emoji
	for _, n := range []string{"party-parrot", "ultrafastparrot", "blobhype", "dino-wave", "yay", "thinking-dino", "ship-it", "hc-heart", "sparkle-cat", "pixel-flame"} {
		emoji[n] = public + "/emoji/" + n + ".svg"
	}
	emoji["parrot"] = "alias:party-parrot"
	emoji["hype"] = "alias:blobhype"
	emoji["wave-dino"] = "alias:dino-wave"
	for len(emoji) < ne {
		n := fmt.Sprintf("%s-%s", adjectives[r.Intn(len(adjectives))], nouns[r.Intn(len(nouns))])
		if r.Intn(2) == 0 {
			n += fmt.Sprintf("-%d", r.Intn(20))
		}
		if _, ok := emoji[n]; ok {
			continue
		}
		emoji[n] = public + "/emoji/" + n + ".svg"
	}
}

func rateLimited(method string, w http.ResponseWriter) bool {
	lim, ok := limitPerMin[method]
	if !ok {
		return false
	}
	winMu.Lock()
	defer winMu.Unlock()
	now := time.Now()
	ws := windows[method][:0]
	for _, t := range windows[method] {
		if now.Sub(t) < time.Minute {
			ws = append(ws, t)
		}
	}
	if len(ws) >= lim {
		retry := int((time.Minute-now.Sub(ws[0]))/time.Second) + 1
		windows[method] = ws
		calls[method+" (429)"]++
		w.Header().Set("Retry-After", strconv.Itoa(retry))
		w.WriteHeader(429)
		json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "ratelimited"})
		log.Printf("429 %s (retry-after %ds)", method, retry)
		return true
	}
	windows[method] = append(ws, now)
	calls[method]++
	return false
}

func api(w http.ResponseWriter, r *http.Request) {
	method := strings.TrimPrefix(r.URL.Path, "/api/")
	w.Header().Set("Content-Type", "application/json")
	if r.Header.Get("Authorization") != "Bearer "+token {
		json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid_auth"})
		return
	}
	if rateLimited(method, w) {
		return
	}
	r.ParseForm()
	reply := func(m map[string]any) { m["ok"] = true; json.NewEncoder(w).Encode(m) }
	page := func(n int) (int, int, string) { // offset,limit,... from cursor
		lim, _ := strconv.Atoi(r.Form.Get("limit"))
		if lim <= 0 || lim > 1000 {
			lim = 100
		}
		off := 0
		if c := r.Form.Get("cursor"); c != "" {
			off, _ = strconv.Atoi(strings.TrimPrefix(c, "c"))
		}
		end := off + lim
		next := ""
		if end < n {
			next = "c" + strconv.Itoa(end)
		} else {
			end = n
		}
		return off, end, next
	}
	switch method {
	case "auth.test":
		reply(map[string]any{"url": "https://hackclub-demo.slack.com/", "team": "Hack Club (mock)", "team_id": "T0MOCK", "user_id": "U0BOT0001"})
	case "emoji.list":
		reply(map[string]any{"emoji": emoji})
	case "conversations.list":
		var vis []channel
		for _, c := range channels {
			if c.IsArchived && r.Form.Get("exclude_archived") == "true" {
				continue
			}
			vis = append(vis, c)
		}
		sort.Slice(vis, func(i, j int) bool { return vis[i].ID < vis[j].ID })
		off, end, next := page(len(vis))
		reply(map[string]any{"channels": vis[off:end], "response_metadata": map[string]string{"next_cursor": next}})
	case "users.list":
		off, end, next := page(len(users))
		reply(map[string]any{"members": users[off:end], "response_metadata": map[string]string{"next_cursor": next}})
	case "users.info":
		id := r.Form.Get("user")
		for _, u := range users {
			if u.ID == id {
				reply(map[string]any{"user": u})
				return
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "user_not_found"})
	default:
		json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "unknown_method"})
	}
}

var glyphs = map[string]string{"party-parrot": "🦜", "ultrafastparrot": "🦜", "blobhype": "🥳", "dino-wave": "🦖", "yay": "🎉", "thinking-dino": "🦕", "ship-it": "🚢", "hc-heart": "❤", "sparkle-cat": "🐱", "pixel-flame": "🔥"}
var palette = []string{"#e06c75", "#e5c07b", "#98c379", "#56b6c2", "#61afef", "#c678dd", "#d19a66", "#be5046"}

func emojiImg(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/emoji/"), ".svg")
	col := palette[hash(name)%uint32(len(palette))]
	label := ""
	if g, ok := glyphs[name]; ok {
		label = fmt.Sprintf(`<text x="16" y="23" font-size="19" text-anchor="middle">%s</text>`, g)
		col = map[string]string{"party-parrot": "#2f6b3a", "ultrafastparrot": "#6b2f6b", "blobhype": "#8a6d1f", "dino-wave": "#2f6b4a", "yay": "#7a3a2a", "thinking-dino": "#2a5a6b", "ship-it": "#2a3f6b", "hc-heart": "#8a2a3a", "sparkle-cat": "#5a4a8a", "pixel-flame": "#8a4a1a"}[name]
	} else {
		label = fmt.Sprintf(`<text x="16" y="21" font-size="12" font-family="sans-serif" font-weight="700" fill="#111" text-anchor="middle">%s</text>`, strings.ToUpper(name[:min(2, len(name))]))
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	fmt.Fprintf(w, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><circle cx="16" cy="16" r="15" fill="%s"/>%s</svg>`, col, label)
}

func avatarImg(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/avatar/"), ".svg")
	col := palette[hash(id)%uint32(len(palette))]
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	ch := "?"
	for _, u := range users {
		if u.ID == id {
			ch = strings.ToUpper(string([]rune(u.Profile.Real)[:1]))
			break
		}
	}
	fmt.Fprintf(w, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><rect width="24" height="24" rx="4" fill="%s"/><text x="12" y="17" font-size="13" font-family="sans-serif" font-weight="700" fill="#fff" text-anchor="middle">%s</text></svg>`, col, ch)
}

// flaron-compatible directory endpoints: substring search, capped, with a bit of latency.
func dirUsers(w http.ResponseWriter, r *http.Request) {
	time.Sleep(120 * time.Millisecond)
	winMu.Lock()
	calls["dir users/search"]++
	winMu.Unlock()
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	out := []map[string]any{}
	if q != "" {
		for _, u := range users {
			if u.Deleted {
				continue
			}
			if strings.Contains(strings.ToLower(u.Profile.Display+" "+u.Profile.Real+" "+u.Name), q) {
				out = append(out, map[string]any{"id": u.ID, "name": u.Name, "real_name": u.Profile.Real, "display_name": u.Profile.Display})
				if len(out) >= 25 {
					break
				}
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"data": out})
}

func dirChannels(w http.ResponseWriter, r *http.Request) {
	time.Sleep(120 * time.Millisecond)
	winMu.Lock()
	calls["dir channels/search"]++
	winMu.Unlock()
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	out := []map[string]any{}
	if q != "" {
		for _, c := range channels {
			if strings.Contains(c.Name, q) {
				out = append(out, map[string]any{"id": c.ID, "name": c.Name, "created": 1394496335, "creator": "U0MIRA001"})
				if len(out) >= 25 {
					break
				}
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"data": out})
}
