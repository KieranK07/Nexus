# Internals

## Remote MCP endpoint

Setting `NEXUS_MCP_TOKEN` mounts a remote MCP server at `/mcp/<token>` (reached
over the same Cloudflare Tunnel). It exposes two generic tools, `list_sources`
and `query(source)`, that read the module registry, so an external agent
(claude.ai) can query **any** registered module and every module added later,
with no per-module code. A module may implement `mcp.Detailer` (`MCPData`) to
return richer detail than its dashboard card; `networth` does, so `query
networth` lists every linked bank/brokerage account by name (e.g. a Roth IRA),
each holding, and manual balances, letting the agent answer specific questions
like a single account's balance. It is **read-only**; there are no state-changing
tools, and every query is written to the audit log.

**Auth** (layered on the one `NEXUS_MCP_TOKEN` secret):

- the secret is the URL path segment; the endpoint 404s without it;
- token issuance is gated on it (the OAuth `client_id` must equal it), so the
  OAuth endpoints are not an open token oracle;
- the endpoint requires a valid, signed, expiring bearer that the OAuth flow
  mints (12 h access / 30 d refresh), so a leaked token dies on expiry and a
  forged one fails the HMAC check, **for remote callers**. Local loopback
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

## Claude assistant + memory

The "Ask Nexus" module talks to the Anthropic Messages API directly (hand-rolled
HTTP, `internal/claude`) using `ANTHROPIC_API_KEY`, never the Claude
subscription or Claude Code auth. The key lives only server-side; it is never
sent to the frontend or written to the audit log (the audit records the event,
model, and token counts, never prompt/response content).

**Models** (config constants, easy to bump): default `claude-haiku-4-5`,
escalation `claude-sonnet-4-6`.

**Model routing** (`internal/claude/route.go`): Haiku is the default. It
escalates to Sonnet when (a) the caller passes an explicit `hard` flag, or (b) a
cheap heuristic fires: the input is long (> 600 chars) or contains a complexity
keyword (`analyze`, `compare`, `why`, `plan`, `debug`, …). The chosen model and
the reason are returned in the response metadata and shown in the UI.

**Memory** (`internal/memory`), kept compact and token-efficient:

- A single **bounded profile** (curated durable facts/preferences), capped at
  24 facts / 24 preferences / 600-char summary.
- An append-only **notes** table of timestamped observations.
- **Prompt assembly** injects only the profile plus a few recent notes, under a
  documented **1500-token budget** (`memory.DefaultBudget`), never the whole
  history. Token cost is estimated (~4 chars/token) before the call; real counts
  come back in the API usage.
- A **weekly summarizer** (wired via the module `Scheduler` seam) folds notes
  into the profile via Claude and prunes the table (keeping the 10 newest +
  pinned), so storage never grows unbounded. Without a key it prunes only.

**On rails:** Claude reads context and *drafts*/*proposes*; it never sends mail
or creates events on its own. `/api/claude/draft` only *returns* a proposed
subject/body; saving to Gmail happens via the Gmail compose path on an explicit
confirm (a draft, never a send). A "remember this" note is written only after the
owner confirms (`/api/claude/remember`); the model proposes it via a trailing
`REMEMBER:` line, never writes it itself.

**Endpoints** (all session-gated): `POST /api/claude/ask`,
`GET /api/claude/morning`, `POST /api/claude/draft`, `POST /api/claude/remember`.

**Graceful degradation:** with no/invalid key the assistant card shows
"unavailable", the morning hero falls back to a static greeting, and a failed
call surfaces a clear error, never a crash or blank dashboard.

## Net Worth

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
  There is no binary float in storage or in the running total; floats appear
  only at the edges (a provider's JSON price, a display-only percentage). See
  `internal/integrations/networth/money.go`.
- **Delta & snapshots.** The 30-day delta compares the live total to the most
  recent snapshot at least 30 days old (or the earliest one available). A
  Scheduler job snapshots monthly (skipping if one exists in the last 28 days);
  `POST /api/networth/snapshot` triggers one on demand.
- **Staleness.** If the oldest manual balance was updated more than 7 days ago,
  the card shows an "update balances" nudge (UI state only, no notification).

## Advisor

The **ADVISOR** tab (`internal/integrations/advisor`) is a financial-advisor chat
that runs on the owner's Claude subscription through the Claude Code CLI, never
the Anthropic API. Each message spawns one headless turn:

```
claude -p --model claude-opus-5-5 --output-format stream-json --verbose
  --include-partial-messages [--resume <session_id>]
  --strict-mcp-config --setting-sources ""
  --append-system-prompt-file ~/.nexus/advisor/advisor_system_prompt.md
  --mcp-config '{"mcpServers":{"advisor":{"type":"http","url":"http://127.0.0.1:<port>/api/advisor-mcp/<token>/<conversation>"}}}'
  --tools ""                         # "WebSearch" when the setting is on
  --allowedTools "mcp__advisor__*"   # + WebSearch
  --disallowedTools "Bash,Edit,Write,Read,WebFetch,Glob,Grep,NotebookEdit"
  --permission-mode dontAsk
```

The message goes in on stdin, the working directory is the empty
`~/.nexus/advisor-sandbox`, and stream-json text deltas are relayed to the
browser over SSE (`POST /api/advisor/chat`).

- **Billing.** `internal/claudecli.Env` strips `ANTHROPIC_API_KEY` and
  `ANTHROPIC_AUTH_TOKEN` from every CLI child (CONSOLE uses it too). At boot,
  `RunSelfTest` runs one tiny Haiku prompt. It passes only if the init event
  reports `apiKeySource: "none"` and the turn reports subscription usage windows
  (`rate_limit_event`). Otherwise the tab shows a warning banner.
- **Isolation.** `--setting-sources ""` keeps the owner's hooks, plugins and
  settings out of the session, and `--strict-mcp-config` ignores their MCP
  servers. Don't swap in `--safe-mode` (it drops `--mcp-config` servers too) or
  `--bare` (it forces API-key auth).
- **Tools.** The MCP endpoint is served in-process, not as a stdio binary, so it
  shares the net worth price cache and the one SQLite writer. It is mounted
  outside the session gate, because the CLI has no cookie. It answers only on
  loopback, only without `CF-Connecting-IP`, only with the per-boot random
  token, and only while that conversation has a turn in flight. Tools:
  `get_snapshot`, `get_accounts`, `get_holdings`, `get_net_worth_history`,
  `get_income`, `get_goals`, `get_quote`, `calculate` (exact arithmetic or
  rebalance sizing), `remember_fact`, `update_fact`, `forget_fact` and
  `search_facts`. None of them move money or touch files.
- **Snapshot.** Built fresh on each call from `networth.Module.Current` (the
  tab's own `gather`) plus `account_labels`, `target_allocations`, `goals`,
  `income` and the last 90 days of `nw_snapshots`. Plaid's account subtype drives
  the retirement and tax-treatment split, and earmarked accounts are carved out
  of deployable cash. Asset class, sector and AI/semiconductor look-through come
  from a static ticker table; unknown tickers are listed as unclassified.
- **Memory.** Facts (`advisor_facts`) and conversation summaries
  (`conversation_summaries`, FTS5-indexed) live in SQLite. A turn that starts a
  CLI session gets a `<nexus_memory>` block in front of the message: every
  active fact, the 5 newest summaries, older summaries that match the question,
  and, for a rotated or expired session, that conversation's own history. A
  Sonnet call summarizes conversations that have been idle for 30 minutes (a
  scheduler job every 10 minutes). After 20 messages in one CLI session, it
  summarizes and the next turn starts a fresh session. If a session was pruned
  by the CLI, the turn falls back to a fresh session with memory injected.
- **Limits.** A `rejected` rate-limit event, or a usage-limit result, shows
  "Opus limit hit, resets at X". With the Sonnet fallback setting on, the turn
  reruns on `claude-sonnet-5-5`, and later turns go straight to Sonnet until
  the reset. The header shows the subscription's 5-hour and 7-day usage instead
  of a dollar cost.
- **Migration.** `0012_advisor.sql` applies automatically on the next start.
  Subtype and cost basis fill in on the next Plaid sync.

