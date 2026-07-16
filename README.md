# Nexus

A private, single-user personal dashboard — the central OS for one person's
life. Go backend, React/TS frontend, SQLite, WebAuthn passkey auth, reached
only by the owner over a Cloudflare Tunnel. Ships as a single embedded binary.

> Security is the top priority. The server binds to `127.0.0.1` only, encrypts
> secrets at rest, and gates everything behind a passkey. See `CLAUDE.md` for
> the full security model.

## Status

The React/TS/Vite frontend is built and embedded via `go:embed` and served
behind the session auth. The UI is a full-bleed operator shell with a top status
bar (nav + clock) and these tabs:

- **CONSOLE** — a centered chat assistant (talks to Claude) plus the morning
  briefing.
- **NET WORTH** — holdings valued at live prices, manual cash/liability
  balances, monthly snapshots, a 30-day delta + sparkline.
- **EMAIL** — a full Gmail browser: folders/search, sanitized HTML reading pane,
  compose, draft, send.
- **CALENDAR** — a month grid across your Google calendars with a picker,
  multi-day event bars, and event creation.
- **TERMINAL** — the real interactive `claude` CLI (and a plain shell) in the
  browser over a PTY.
- **CONTROL** — monitor/run processes & services via owner-defined commands.
- **HOME** — smart-home control (SmartThings; TP-Link Kasa fallback).
- **MEMORY** — an Obsidian-style force graph of the long-term memory notes.

Cards and routes are driven by the backend module registry — registering a
module makes it appear with no other backend changes. The CSP is same-origin
only (class-based styling; no inline `style`; inline SVG only).

Core platform: config + SQLite (embedded migrations) + AES-GCM secret
encryption + append-only audit log on a loopback-only server; WebAuthn
enrollment + login, cookie sessions with CSRF, one-time recovery code.

## Frontend build

The Go binary embeds `web/dist`. Build the frontend before building the binary:

```sh
npm --prefix web install     # first time
npm --prefix web run build   # -> web/dist (embedded by go:embed)
go build -o nexus.exe ./cmd/nexus
```

A fresh checkout has no `web/dist` build (only a `.gitkeep`); until you run the
build, the server returns a clear "frontend not built" message instead of the
SPA. `go run`/`go build` still compile.

## Reviewing the dashboard locally (no tunnel needed)

The dashboard requires a session, so you enroll a throwaway **localhost** passkey
to view it (this credential is separate from the real `dash.example.com` one —
see the RP note above):

1. In `.env`: `NEXUS_RP_ID=localhost`, `NEXUS_ORIGIN=http://localhost:8765`, and
   a temporary `NEXUS_SETUP_TOKEN`.
2. `npm --prefix web run build && go run ./cmd/nexus`
3. Open `http://localhost:8765`, enroll with Windows Hello / a security key, save
   the recovery code — the dashboard then renders.

## Adding a module

The dashboard is driven entirely by the backend registry; no frontend edits are
needed for a new module to appear.

1. Create a package under `internal/integrations/<name>/` whose type implements
   `integrations.Module`:
   - `Name() string` — stable id, used for routing (`/api/<name>`) and the card.
   - `Routes(r chi.Router)` — mount the module's API routes (already scoped under
     `/api/<name>` and behind session auth).
   - `Data(ctx) (any, error)` — return an `integrations.Card` (title, mono label,
     optional status pill, metrics, lines, note). The generic frontend renderer
     turns any `Card` into a dashboard card.
2. Register it in `cmd/nexus/main.go` with one line:
   `<name>.Register(registry)` (or `registry.Register(<name>.New(...))`).

That's it — the card appears via `/api/dashboard` and the routes mount
automatically. See `internal/integrations/stub/stub.go` for a worked example.

## Requirements

- Go 1.26+
- Node 20+ / npm (for the frontend, Phase 2+)

## Quick start

```sh
# 1. Configure
cp .env.example .env
go run ./cmd/nexus genkey      # prints a base64 master key
# paste it into NEXUS_MASTER_KEY in .env

# 2. Run
go run ./cmd/nexus            # serves http://127.0.0.1:8765
```

Visit http://127.0.0.1:8765 for the placeholder page, or
http://127.0.0.1:8765/healthz for the health check.

## Configuration

All configuration is read from the environment, populated from a local `.env`
file (gitignored). Every variable is documented in `.env.example`. Required at
boot:

| Variable           | Required        | Purpose                                    |
| ------------------ | --------------- | ------------------------------------------ |
| `NEXUS_MASTER_KEY` | **yes**         | base64 AES-256 key; encrypts secrets at rest |
| `NEXUS_PORT`       | no (def. 8765)  | loopback port                              |
| `NEXUS_DB_PATH`    | no (def. nexus.db) | SQLite file path                        |

Auth (Phase 1) additionally requires the relying-party identity at boot:

| Variable        | Required | Purpose                                          |
| --------------- | -------- | ------------------------------------------------ |
| `NEXUS_RP_ID`   | **yes**  | WebAuthn RP id (effective domain), no default    |
| `NEXUS_ORIGIN`  | **yes**  | full origin the browser sends                    |

Other phase-specific variables (`NEXUS_SETUP_TOKEN`, `NEXUS_ACTION_TOKEN`,
`NEXUS_MCP_TOKEN`, `ANTHROPIC_API_KEY`, `GOOGLE_*`, `FINNHUB_API_KEY` /
`TWELVEDATA_API_KEY`) are documented in `.env.example` and validated by the phase
that needs them.

### Remote MCP endpoint

Setting `NEXUS_MCP_TOKEN` mounts a remote MCP server at `/mcp/<token>` (reached
over the same Cloudflare Tunnel). It exposes two generic tools, `list_sources`
and `query(source)`, that read the module registry, so an external agent
(claude.ai) can query **any** registered module and every module added later,
with no per-module code. A module may implement `mcp.Detailer` (`MCPData`) to
return richer detail than its dashboard card — `networth` does, so `query
networth` lists every linked bank/brokerage account by name (e.g. a Roth IRA),
each holding, and manual balances, letting the agent answer specific questions
like a single account's balance. It is **read-only**; there are no state-changing
tools, and every query is written to the audit log.

**Auth** (layered on the one `NEXUS_MCP_TOKEN` secret):

- the secret is the URL path segment — the endpoint 404s without it;
- token issuance is gated on it (the OAuth `client_id` must equal it), so the
  OAuth endpoints are not an open token oracle;
- the endpoint requires a valid, signed, expiring bearer that the OAuth flow
  mints (12 h access / 30 d refresh), so a leaked token dies on expiry and a
  forged one fails the HMAC check — **for remote callers**. Local loopback
  callers (Claude Code on the same box) are exempt from the bearer: the server
  binds loopback only, so a request without a `CF-Connecting-IP` header
  originated on this machine, where `.env` and the secret path are already
  reachable. The tunnel always sets that header and a remote client can't strip
  it, so its absence reliably means local. This is why Claude Code connects with
  just the URL (no OAuth), while claude.ai does the full handshake.

Add it as a claude.ai custom connector with URL
`https://dash.example.com/mcp/<token>` **and the same token value in the "OAuth
Client ID" field** (that value gates the OAuth handshake). Rotating the secret
invalidates the URL, the connector's authorization, and all outstanding tokens
at once.

## Auth & passkey enrollment (Phase 1)

Enrollment is gated: the registration route works **only** while
`NEXUS_SETUP_TOKEN` is set **and** no passkey exists yet. Once one credential is
enrolled, the route returns 404 — Nexus holds exactly one passkey.

To enroll:

1. Set in `.env`: `NEXUS_RP_ID`, `NEXUS_ORIGIN`, and a one-time
   `NEXUS_SETUP_TOKEN` (any high-entropy string; `go run ./cmd/nexus genkey`
   works).
2. Start the server and open it in a browser (see RP note below).
3. Click **Enroll passkey**, paste the setup token, complete the
   Face ID / Touch ID / security-key prompt.
4. **Copy the one-time recovery code shown** — it is displayed once and only its
   Argon2id hash is stored.
5. Remove `NEXUS_SETUP_TOKEN` from `.env` and restart. Use **Log in** thereafter.

If you lose the passkey, **Recovery code** signs you in once (the code is then
spent); re-enroll a new passkey afterward.

### RP ID note — local vs production are separate enrollments

A passkey is cryptographically bound to one **RP ID**. A credential enrolled
against `localhost` will **not** work on `dash.example.com`, and vice-versa —
they are independent enrollments.

- **Production** (real use): `NEXUS_RP_ID=dash.example.com`,
  `NEXUS_ORIGIN=https://dash.example.com`. Enroll through the tunnel at the real
  domain.
- **Local smoke test** (throwaway): `NEXUS_RP_ID=localhost`,
  `NEXUS_ORIGIN=http://localhost:8765`, and open `http://localhost:8765`
  directly. Do not reuse this credential on the domain.

There is no baked-in default for `NEXUS_RP_ID` / `NEXUS_ORIGIN`; both must be set
explicitly so a credential is never enrolled against the wrong RP by accident.

## Google — Gmail + Calendar (Phase 3)

Gmail and Calendar are modules behind a shared OAuth2 token manager. They are
only wired when `GOOGLE_CLIENT_ID` / `GOOGLE_CLIENT_SECRET` are set; otherwise the
dashboard runs without those cards.

Setup:

1. In Google Cloud Console create an **OAuth 2.0 Client (Web application)** with
   scopes `gmail.readonly`, `gmail.compose`, `calendar.events`.
2. Add the redirect URI — derived from `NEXUS_ORIGIN` as
   `<NEXUS_ORIGIN>/api/oauth/google/callback`. Register the production URI
   (`https://dash.example.com/api/oauth/google/callback`) and, for local review,
   `http://localhost:8765/api/oauth/google/callback`.
3. Put the client id/secret in `.env` and start the server.
4. On the dashboard, the Email/Calendar cards show **Connect Google**; clicking it
   runs the consent flow and returns you to the dashboard.

Security properties:

- The **refresh token is encrypted at rest** (AES-256-GCM via `internal/crypto`,
  keyed by `NEXUS_MASTER_KEY`) in the `secrets` table — never plaintext, never
  logged. The audit log records the *event* (`oauth.connect/refresh/revoked/…`),
  never the token.
- Token refresh is **concurrency-safe**: a per-provider mutex held across the
  refresh call guarantees at most one refresh for any number of concurrent
  callers (no races, no double-spend of the rotated refresh token).
- The OAuth **callback is public** (Google redirects cross-site, so the
  SameSite=Strict session cookie isn't sent); it is protected by a single-use,
  unguessable `state` token instead. Connect/disconnect stay behind the session.
- Cards **degrade gracefully**: not-connected shows a connect prompt (not an
  error); a slow/failing live call is skipped+logged under a per-module timeout
  so it can't hang or blank the dashboard; a revoked/expired token surfaces a
  **Reconnect Google** state instead of retry-spamming.
- Claude is **not** involved here (Phase 4). Gmail is **drafts only** (never
  auto-sends); calendar events are created only via an explicit confirm in the UI.

## Claude assistant + memory (Phase 4)

The "Ask Nexus" module talks to the Anthropic Messages API directly (hand-rolled
HTTP, `internal/claude`) using `ANTHROPIC_API_KEY` — never the Claude
subscription or Claude Code auth. The key lives only server-side; it is never
sent to the frontend or written to the audit log (the audit records the event,
model, and token counts — never prompt/response content).

**Models** (config constants, easy to bump): default `claude-haiku-4-5`,
escalation `claude-sonnet-4-6`.

**Model routing** (`internal/claude/route.go`): Haiku is the default. It
escalates to Sonnet when (a) the caller passes an explicit `hard` flag, or (b) a
cheap heuristic fires — the input is long (> 600 chars) or contains a complexity
keyword (`analyze`, `compare`, `why`, `plan`, `debug`, …). The chosen model and
the reason are returned in the response metadata and shown in the UI.

**Memory** (`internal/memory`), kept compact and token-efficient:

- A single **bounded profile** (curated durable facts/preferences) — capped at
  24 facts / 24 preferences / 600-char summary.
- An append-only **notes** table of timestamped observations.
- **Prompt assembly** injects only the profile plus a few recent notes, under a
  documented **1500-token budget** (`memory.DefaultBudget`) — never the whole
  history. Token cost is estimated (~4 chars/token) before the call; real counts
  come back in the API usage.
- A **weekly summarizer** (wired via the module `Scheduler` seam) folds notes
  into the profile via Claude and prunes the table (keeping the 10 newest +
  pinned), so storage never grows unbounded. Without a key it prunes only.

**On rails:** Claude reads context and *drafts*/*proposes* — it never sends mail
or creates events on its own. `/api/claude/draft` only *returns* a proposed
subject/body; saving to Gmail happens via the Phase 3 compose path on an explicit
confirm (a draft, never a send). A "remember this" note is written only after the
owner confirms (`/api/claude/remember`); the model proposes it via a trailing
`REMEMBER:` line, never writes it itself.

**Endpoints** (all session-gated): `POST /api/claude/ask`,
`GET /api/claude/morning`, `POST /api/claude/draft`, `POST /api/claude/remember`.

**Graceful degradation:** with no/invalid key the assistant card shows
"unavailable", the morning hero falls back to a static greeting, and a failed
call surfaces a clear error — never a crash or blank dashboard.

## Net Worth (Phase 5)

The Net Worth module tracks holdings (valued at live prices), manual cash and
liability balances, and monthly snapshots. It appears as a compact card on the
dashboard (total, 30-day delta, sparkline, staleness nudge) and a full **NET
WORTH** tab with editable holdings/balances and a "Take snapshot" button.

- **Prices.** Equities use whichever of `FINNHUB_API_KEY` / `TWELVEDATA_API_KEY`
  is set; crypto uses CoinGecko (keyless). A crypto holding accepts the common
  symbol (e.g. `BTC`) and resolves it to the CoinGecko id (`bitcoin`) via a
  built-in map of the top ~20 symbols; an unmapped symbol is treated as a raw
  CoinGecko id, so custom coins still work. With no equity key, equities show `–`
  instead of failing.
  Prices are cached in memory for 5 minutes; a provider outage falls back to the
  last-known price, and the error (never the key) is recorded in the audit log.
- **Decimal precision.** Money is stored and summed as **integer cents**;
  quantities are stored as exact decimal text and parsed to 1e8-scaled integers.
  There is no binary float in storage or in the running total — floats appear
  only at the edges (a provider's JSON price, a display-only percentage). See
  `internal/integrations/networth/money.go`.
- **Delta & snapshots.** The 30-day delta compares the live total to the most
  recent snapshot at least 30 days old (or the earliest one available). A
  Scheduler job snapshots monthly (skipping if one exists in the last 28 days);
  `POST /api/networth/snapshot` triggers one on demand.
- **Staleness.** If the oldest manual balance was updated more than 7 days ago,
  the card shows an "update balances" nudge (UI state only — no notification).

## Home automation

The **HOME** tab controls smart-home devices. It has two backends; pick whichever
fits your network.

**SmartThings (recommended).** Link your devices into a Samsung SmartThings
account, then control them through the SmartThings cloud REST API. This reaches
devices on **any** network (e.g. plugs behind a second router) and reads live
on/off state. It uses OAuth: you authorize once in the browser, and the refresh
token is **encrypted at rest** (same machinery as the Google module) and
auto-refreshed.

1. Register an OAuth-In SmartApp (SmartThings CLI: `smartthings apps:create`, or
   `POST https://api.smartthings.com/v1/apps`) with scopes `r:devices:*`,
   `x:devices:*` and redirect URI `<NEXUS_ORIGIN>/api/oauth/smartthings/callback`.
2. Put its client id/secret in `.env` as `SMARTTHINGS_CLIENT_ID` /
   `SMARTTHINGS_CLIENT_SECRET`.
3. On the HOME tab, click **Connect SmartThings** once to authorize.

`GET /api/smartthings/devices` lists switch-capable devices with state;
`POST /api/smartthings/devices/{id}/toggle` flips one (audited).

**TP-Link Kasa (fallback).** `internal/integrations/kasa` speaks the Kasa local
protocol directly (autokey-XOR on port 9999) — no hub, no cloud, no credentials —
discovering devices with a `/24` LAN sweep. This only works when the devices are
on the **same subnet** as the server. A TP-Link cloud mode also exists
(`KASA_USERNAME`/`KASA_PASSWORD` + `KASA_CLOUD=1`) but the cloud login is rejected
when the account has Two-Step Verification enabled, so SmartThings is preferred.

## Claude Code terminal

The **TERMINAL** view runs the real interactive `claude` CLI in the browser. Each
tab spawns one `claude` process inside a pseudo-terminal (ConPTY on Windows) with
its working directory set to a folder you pick, and streams it both ways over a
WebSocket into xterm.js. Because it's the **native interactive TUI**, the context
%, the `/model` and `/status` readouts, and remaining usage come from Claude Code
itself — Nexus reimplements none of them. It is **not** `claude -p`/headless and
never calls the Anthropic API, so usage bills against your Pro/Max subscription.

- **Config.** Set `NEXUS_CC_BASE_DIR` to an allowlisted base directory. Session
  working directories and folder browsing are **confined** to it (no traversal
  above it). Unset ⇒ the endpoints return a clear "set `NEXUS_CC_BASE_DIR`" error.
- **Auth.** `ANTHROPIC_API_KEY` is stripped from the child process, so an API key
  in the server env can't redirect billing to the API. The child uses your
  logged-in `~/.claude` session, or `CLAUDE_CODE_OAUTH_TOKEN` if set (from
  `claude setup-token`). There is no API-key path.
- **Security.** The WebSocket upgrade is behind the same session gate as every
  other route — the PTY runs `claude` with the server's OS privileges and full
  tool access, so the session check is the boundary. Works through the Cloudflare
  Tunnel (WebSockets pass by default).
- **Sessions are not persistent.** Closing a tab (or losing the connection) kills
  the PTY; there is no reattach. _TODO: tmux-style persistence if wanted later._

Requires the `claude` CLI installed and authenticated on the host
(`claude --version`, plus `~/.claude` present or `CLAUDE_CODE_OAUTH_TOKEN` set).

| Variable           | Required | Purpose                                           |
| ------------------ | -------- | ------------------------------------------------- |
| `NEXUS_CC_BASE_DIR`| no       | allowlisted base dir for terminal sessions; unset disables the feature |

## Commands

```sh
go run ./cmd/nexus           # start the server
go run ./cmd/nexus genkey    # generate a master key
go run ./cmd/nexus help      # usage
go test ./...                # run tests
```

## Manual setup steps (owner only)

These are intentionally **not** automated:

- Create the Google Cloud OAuth client (Phase 3).
- Create the Cloudflare Tunnel + DNS records.
- Obtain the Anthropic API key.
- Enroll the passkey in-browser (Phase 1).

Service install (NSSM) and tunnel wiring are documented in Phase 8.
