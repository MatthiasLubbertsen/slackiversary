# Slackiversary

A small editor for writing one long, personal Slack post (a Slackiversary thank-you list, say) where the editor **is** the preview: the post is shown as the Slack message it will become, and you click a line to edit it in place.

![the post](docs/06-the-post.png)

* **Go, single static binary** (stdlib only), dark UI, no build step.
* **Renders like Slack**: `:emoji:` (standard and the workspace's custom images, aliases, skin tones), `#channel` links, `@person` pills, `@channel`/`@here`, and mrkdwn (bold, italic, strike, code, code blocks, quotes, lists, links).
* **Autocomplete** for `:`, `#` and `@` while you type. Display names with spaces, brackets or unicode (`Kate (凯特)`) work; the pick is pinned to the person's Slack ID.
* **Several drafts** side by side (the Drafts button): start a new one, switch, delete. Each has its own autosave and history.
* **Autosave** to the server, 2-tab conflict detection, crash recovery, and a version history.
* **Drag lines** (≡) or whole paragraphs (¶) to reorder. `Alt`+`↑/↓` moves the line you're editing.
* **Copy for Slack**: rich text + plain fallback, or mrkdwn with real IDs for the API.
* Auth is not built in: Tinyauth via Traefik forward-auth (see below).

Extras for a long post: a character counter against Slack's limits (4,000 comfortable / 40,000 hard), a countdown to your Slackiversary (`ANNIVERSARY`, default Dec 21 15:53 Europe/Amsterdam), and a quiet strip that only appears when something needs attention (ambiguous `@alex`, a `#channel` that doesn't exist, an unknown emoji, an `@here` that will ping people).

## Run it

```sh
go build -o slackiversary . && SLACK_TOKEN=xoxb-... ./slackiversary    # http://localhost:8080
```

No token? It still runs (formatting + standard emoji), with a banner saying so.

| env | default | |
|---|---|---|
| `SLACK_TOKEN` / `SLACK_TOKEN_FILE` | | bot or user token. Scopes: `emoji:read`, `channels:read`, `users:read` (+`groups:read` and `SLACK_CHANNEL_TYPES=public_channel,private_channel` for private channels). `users:read` is also used for `users.info`. |
| `DIRECTORY_URL` | | look channels/people up live instead of mirroring them, see below |
| `DATA_DIR` | `./data/var` | drafts, history, Slack caches |
| `ADDR` | `:8080` | |
| `ANNIVERSARY`, `ANNIVERSARY_TZ` | `12-21T15:53`, `Europe/Amsterdam` | |
| `FRAME_ANCESTORS` | | who may embed the app in an iframe: origins separated by spaces (`http://homeassistant.local:8123`), or `*`. Empty = framing refused. |
| `AUTHOR_NAME` | | name shown on the message preview; falls back to the `Remote-Name` / `Remote-User` header, then "You" |
| `REFRESH_EMOJI` / `_CHANNELS` / `_USERS` | `30m` / `1h` / `24h` | local mode only (emoji always) |
| `SNAPSHOT_EVERY` | `2m` | how often an older revision is archived to History |
| `SLACK_API_URL` | `https://slack.com/api` | point at `cmd/mockslack` for development |

## A very large workspace: what is cached, and how

Slack's API has no search for channels or people, so there are two modes:

**Local mirror (default).** Custom emoji: one `emoji.list` call. Channels: `conversations.list` paged at 1000. People: `users.list` paged at 1000 and **resumable** (cursor persisted, so a restart continues instead of restarting; autocomplete works on whatever has loaded so far). Everything is persisted to `DATA_DIR/cache`, served from memory, and refreshed in the background (the old index keeps serving until the new one is complete). Every Slack method has its own pacing slot, so the client stays under the tier limits instead of discovering them via 429s; a 429 pushes that method out by `Retry-After`; 5xx/network errors back off with jitter. With ~100,000 channels that is ~100 paced pages (about 5 minutes the first time, then cached).

**Live lookup (`DIRECTORY_URL`), recommended for 100k channels / 100k+ people.** Nothing about channels or people is mirrored: searches go to a lookup service on demand, through an in-process cache (10 min), request coalescing (20 identical keystroke bursts become 1 upstream request), a concurrency cap and a circuit breaker (autocomplete just goes quiet if the service is down). It speaks the small public API of [flaron](https://flaron.halceon.dev) (`/channels/search?q=`, `/users/search?q=`). Only those two endpoints are used; the per-user endpoint is deliberately never called because it returns identity-verification fields nobody needs for a mention. Trade-off: what you type after `#` / `@` is sent to that service. Emoji and ID lookups (`users.info`) still use your Slack token.

## Pasting into Slack: what each copy format does

Slack's composer decides what to do with the clipboard, and **I could not test against a live Slack client**, so treat this as the intent, and try the 30-second check below:

* **For the Slack composer** (default): `text/html` (bold/italic/strike/code/quote/list/links; standard emoji as unicode, custom emoji as `:shortcodes:`) plus `text/plain` fallback with readable `@name` / `#channel`. Slack only creates real mention/channel pills when you pick them from its *own* menu, so re-pick those after pasting if you want the pings.
* **mrkdwn with IDs**: `<@U…>`, `<#C…|name>`, `<!here>`, with `& < >` escaped. That is exactly what the API, webhooks and Workflow Builder want.
* **Plain text**: what you typed.

30-second check: paste a few lines with a bold word, a custom emoji and an `@name` into a DM to yourself using each format.

## Deploy behind Traefik + Tinyauth

`docker-compose.yml` publishes no port and attaches the router to the existing `tinyauth@docker` middleware:

```sh
cp .env.example .env     # SLACKIVERSARY_HOST, SLACK_TOKEN (and optionally DIRECTORY_URL)
docker compose up -d            # pulls ghcr.io/matthiaslubbertsen/slackiversary:latest (built by CI, amd64 + arm64)
docker compose up -d --build    # or build it locally
```

CI (`.github/workflows/docker.yml`) runs the tests, builds the image on every PR, and pushes to GHCR from `main`. If the package is private, `docker login ghcr.io` first or make it public.

This is a **single-user app**: drafts belong to nobody, and everyone who can reach the app sees and edits the same set of drafts. Who is logged in does not matter, and neither does whether anyone is: a Tinyauth IP bypass (no login from a trusted address) gets exactly what a logged-in session gets. The `Remote-Name` / `Remote-User` headers are only used as the name on the message preview, and `AUTHOR_NAME` overrides them (set it if you use an IP bypass, since a bypassed request carries no headers and the preview would say "You"). The app makes no access decisions at all, so it **must not be reachable except through Traefik** (the compose file only `expose`s the port).

Each draft is a folder in `DATA_DIR/drafts/<id>/` (`draft.json` + `history/`), and the address bar carries the open one as `/?d=<id>`; without it you get the most recently edited draft. Deleting a draft moves its folder to `DATA_DIR/drafts/.trash/`, so a wrong click can be undone by hand. Upgrading from the per-user version needs nothing: the old per-user folders have the same layout and simply show up as drafts.

## Development & tests

```sh
go test ./...                    # Slack client (429/retry/pacing), caches, remote directory, drafts, HTTP API
node --test test/                # the mrkdwn parser/renderer/serializers
go run ./cmd/mockslack -channels 100000 &   # fake Slack API: 40k people, 100k channels, real 429s
DIRECTORY_URL=http://localhost:9100 SLACK_TOKEN=xoxb-mock-token SLACK_API_URL=http://localhost:9100/api ADDR=:8081 go run .
BASE=http://localhost:8081 node e2e/e2e.js    # drives Chromium through the whole flow (needs playwright)
```

![demo](docs/slackiversary-demo.gif)

More screenshots and the recording are in [`docs/`](docs).
