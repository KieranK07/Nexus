# Setup and integrations

Every integration is optional except the passkey. Variables are documented in
[`.env.example`](../.env.example).

## Auth & passkey enrollment

Enrollment is gated: the registration route works **only** while
`NEXUS_SETUP_TOKEN` is set **and** no passkey exists yet. Once one credential is
enrolled, the route returns 404; Nexus holds exactly one passkey.

To enroll:

1. Set in `.env`: `NEXUS_RP_ID`, `NEXUS_ORIGIN`, and a one-time
   `NEXUS_SETUP_TOKEN` (any high-entropy string; `go run ./cmd/nexus genkey`
   works).
2. Start the server and open it in a browser (see RP note below).
3. Click **Enroll passkey**, paste the setup token, complete the
   Face ID / Touch ID / security-key prompt.
4. **Copy the one-time recovery code shown**; it is displayed once and only its
   Argon2id hash is stored.
5. Remove `NEXUS_SETUP_TOKEN` from `.env` and restart. Use **Log in** thereafter.

If you lose the passkey, **Recovery code** signs you in once (the code is then
spent); re-enroll a new passkey afterward.

### RP ID note: local vs production are separate enrollments

A passkey is cryptographically bound to one **RP ID**. A credential enrolled
against `localhost` will **not** work on `dash.example.com`, and vice-versa;
they are independent enrollments.

- **Production** (real use): `NEXUS_RP_ID=dash.example.com`,
  `NEXUS_ORIGIN=https://dash.example.com`. Enroll through the tunnel at the real
  domain.
- **Local smoke test** (throwaway): `NEXUS_RP_ID=localhost`,
  `NEXUS_ORIGIN=http://localhost:8765`, and open `http://localhost:8765`
  directly. Do not reuse this credential on the domain.

There is no baked-in default for `NEXUS_RP_ID` / `NEXUS_ORIGIN`; both must be set
explicitly so a credential is never enrolled against the wrong RP by accident.

## Google: Gmail + Calendar

Gmail and Calendar are modules behind a shared OAuth2 token manager. They are
only wired when `GOOGLE_CLIENT_ID` / `GOOGLE_CLIENT_SECRET` are set; otherwise the
dashboard runs without those cards.

Setup:

1. In Google Cloud Console create an **OAuth 2.0 Client (Web application)** with
   scopes `gmail.readonly`, `gmail.compose`, `gmail.send`, `calendar.events`,
   `calendar.readonly`.
2. Add the redirect URI, derived from `NEXUS_ORIGIN` as
   `<NEXUS_ORIGIN>/api/oauth/google/callback`. Register the production URI
   (`https://dash.example.com/api/oauth/google/callback`) and, for local review,
   `http://localhost:8765/api/oauth/google/callback`.
3. Put the client id/secret in `.env` and start the server.
4. On the dashboard, the Email/Calendar cards show **Connect Google**; clicking it
   runs the consent flow and returns you to the dashboard.

Security properties:

- The **refresh token is encrypted at rest** (AES-256-GCM via `internal/crypto`,
  keyed by `NEXUS_MASTER_KEY`) in the `secrets` table, never plaintext, never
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
- Mail is sent only from the EMAIL tab's Send button, and calendar events are
  created only via an explicit confirm in the UI. The assistant never sends or
  creates on its own.

## Plaid bank linking

Optional. Set `PLAID_CLIENT_ID` and `PLAID_SECRET` (from
dashboard.plaid.com/developers/keys) and, for real institutions,
`PLAID_ENV=production` (default `sandbox`, Plaid's test banks). The NET WORTH
tab then shows a **Link account** button that opens Plaid Link.

- Link requests the `transactions` product, with `investments` as an optional
  consented product so brokerages also report holdings.
- The public token is exchanged server-side for an access token, which is
  **encrypted at rest** like the other OAuth secrets.
- Balances, holdings and transactions sync on a schedule. Depository accounts
  count as cash, investment accounts as invested, credit and loans as
  liabilities.
- Plaid Link loads from `cdn.plaid.com`, so the CSP allowlists that origin for
  scripts and frames and the Plaid API hosts for `connect-src`.
- Unset = the linked-accounts panel stays in its not-configured state.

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
protocol directly (autokey-XOR on port 9999), with no hub, cloud or credentials,
discovering devices with a `/24` LAN sweep. This only works when the devices are
on the **same subnet** as the server. A TP-Link cloud mode also exists
(`KASA_USERNAME`/`KASA_PASSWORD` + `KASA_CLOUD=1`) but the cloud login is rejected
when the account has Two-Step Verification enabled, so SmartThings is preferred.

## Browser terminal (CONSOLE)

The **CONSOLE** tab is a real shell in the browser: each tab is a PTY (ConPTY on
Windows) streamed over a WebSocket into xterm.js. Inside it, `claude` opens a
structured chat pane backed by a Claude Code session, `claude -cli` runs the
normal interactive TUI in place, and anything else runs in the shell. It never
calls the Anthropic API directly, so usage bills against the Claude
subscription.

- **Config.** Set `NEXUS_CC_BASE_DIR` to an allowlisted base directory. Session
  working directories and folder browsing are **confined** to it (no traversal
  above it). Unset ⇒ the endpoints return a clear "set `NEXUS_CC_BASE_DIR`" error.
- **Auth.** `ANTHROPIC_API_KEY` is stripped from the child process, so an API key
  in the server env can't redirect billing to the API. The child uses your
  logged-in `~/.claude` session, or `CLAUDE_CODE_OAUTH_TOKEN` if set (from
  `claude setup-token`). There is no API-key path.
- **Security.** The WebSocket upgrade is behind the same session gate as every
  other route; the PTY runs `claude` with the server's OS privileges and full
  tool access, so the session check is the boundary. Works through the Cloudflare
  Tunnel (WebSockets pass by default).
- **Sessions persist.** The server keeps a shell's PTY alive across a dropped
  socket and replays recent output on reattach, so a reload or tunnel blip
  reconnects to the same shell. Detached shells are reaped after 24 hours. Chat
  tabs are not restored.

Requires the `claude` CLI installed and authenticated on the host
(`claude --version`, plus `~/.claude` present or `CLAUDE_CODE_OAUTH_TOKEN` set).

| Variable           | Required | Purpose                                           |
| ------------------ | -------- | ------------------------------------------------- |
| `NEXUS_CC_BASE_DIR`| no       | allowlisted base dir for terminal sessions; unset disables the feature |
