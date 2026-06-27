# Nexus — agent instructions

Nexus is a **private, single-user** personal dashboard ("the central OS for my
life"). It runs on a Windows PC, is reached only by the owner at
`https://dash.example.com`, and is gated behind a WebAuthn passkey. **Security
is the top priority** — this box holds Gmail tokens, calendar, financial
figures, and an Anthropic API key, on the same LAN as a homelab.

## Non-negotiable security rules

- The Go server listens on **127.0.0.1 only** — never 0.0.0.0.
- **No secrets in the repo.** Real values come from `.env` (gitignored). Every
  variable is documented in `.env.example`. Missing secrets must fail with a
  clear message naming the variable and where to get it.
- **Encrypt secrets at rest** in SQLite via `internal/crypto` (AES-256-GCM),
  keyed by `NEXUS_MASTER_KEY`.
- **WebAuthn: exactly one credential.** Registration is reachable only when
  `NEXUS_SETUP_TOKEN` is set AND no credential exists; afterwards it 404s. A
  one-time recovery code is shown once at enrollment; only its hash is stored.
- Sessions: secure, HttpOnly, SameSite=Strict cookies, short TTL + refresh.
  CSRF protection on all state-changing routes.
- `/api/action/ask` uses a **separate bearer token** (`NEXUS_ACTION_TOKEN`),
  constant-time compared, **read-only Q&A only**, rate-limited.
- Append-only **audit log** (`internal/audit`) for every auth event, OAuth
  refresh, Claude call, and state change. Never log secrets.
- Claude stays on rails: it may read context and *draft* emails / *propose*
  events, but creating events or sending email always needs an explicit UI
  confirm. Nexus is **not** an autonomous agent.

## Tech stack (locked)

- Backend: Go, chi router, `modernc.org/sqlite` (pure Go, no cgo).
- Frontend: React + TypeScript + Vite, built to static assets and embedded via
  `go:embed` → single binary.
- Auth: `github.com/go-webauthn/webauthn`.
- AI: Anthropic Messages API directly. Models: `claude-haiku-4-5` (default),
  `claude-sonnet-4-6` (escalation). Key from `ANTHROPIC_API_KEY`.
- Edge: Cloudflare Tunnel terminates TLS and reaches the loopback Go port.

## Architecture — modular integrations

Every capability implements `integrations.Module` (`Name`, `Routes`, `Data`) and
self-registers in the registry. Optional periodic work via the `Scheduler`
interface. Adding a module should mean dropping in one package + registering it,
nothing else.

## Layout

```
cmd/nexus/main.go         entrypoint, genkey subcommand, loopback bind
internal/config/          env loading + validation
internal/db/              sqlite + embedded migrations runner
internal/crypto/          AES-GCM secret encryption
internal/audit/           append-only audit log
internal/auth/            webauthn, sessions, csrf, bearer, recovery (Phase 1)
internal/memory/          profile + notes + summarizer (Phase 4)
internal/claude/          anthropic client + model routing (Phase 4)
internal/integrations/    Module interface + registry + per-module packages
internal/server/          http handlers, middleware, static embed
web/                      React + TS + Vite
scripts/                  build / run / service-install helpers
```

## Conventions

Match `fms-admin` style (Go + React/TS/Vite, SQLite, audit logging, NSSM
service). Be terse and direct. Forward-only SQL migrations named
`NNNN_description.sql` in `internal/db/migrations/`.

## Phases — STOP after each for review

0 scaffold · 1 auth · 2 shell+registry · 3 Google · 4 Claude+memory ·
5 net worth · 6 remaining modules · 7 action button · 8 packaging.

## Things the agent must NOT do (owner does these manually)

- Create the Google Cloud project / OAuth client.
- Create the Cloudflare Tunnel or DNS records.
- Obtain or invent the Anthropic API key or any secret.
- Perform the passkey enrollment (done in-browser).

For each: scaffold config, document the variable in `.env.example` + README,
read it at runtime, and fail clearly when it is missing.
