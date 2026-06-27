-- 0004_networth: net worth module (Phase 5).
-- Money is stored as INTEGER cents and quantities as exact decimal TEXT, so
-- there is never a binary float in storage (no rounding drift). Calculations use
-- integer/big.Int math; see internal/integrations/networth/money.go.

-- Tradable positions. `qty` is the exact decimal the owner entered, kept as text
-- and parsed to a 1e8-scaled integer for math (supports fractional shares/crypto).
CREATE TABLE holdings (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    ticker     TEXT    NOT NULL,
    qty        TEXT    NOT NULL DEFAULT '0',
    type       TEXT    NOT NULL CHECK (type IN ('equity', 'crypto')),
    label      TEXT    NOT NULL DEFAULT '',
    created_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
-- One row per (ticker, type) so POST can upsert a position.
CREATE UNIQUE INDEX idx_holdings_ticker_type ON holdings (ticker, type);

-- Manually-tracked cash and liabilities. `amount_cents` is integer cents.
CREATE TABLE manual_balances (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    label        TEXT    NOT NULL,
    amount_cents INTEGER NOT NULL DEFAULT 0,
    kind         TEXT    NOT NULL CHECK (kind IN ('cash', 'liability')),
    updated_at   TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

-- Monthly point-in-time snapshots driving the sparkline and 30-day delta.
CREATE TABLE nw_snapshots (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    captured_at       TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    total_cents       INTEGER NOT NULL,
    liquid_cents      INTEGER NOT NULL,
    invested_cents    INTEGER NOT NULL,
    liabilities_cents INTEGER NOT NULL
);
CREATE INDEX idx_nw_snapshots_captured ON nw_snapshots (captured_at);
