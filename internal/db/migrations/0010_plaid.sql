-- Switch bank sync from Teller.io to Plaid (free Trial plan). Teller's tables
-- (migration 0009) are dropped; Plaid replaces them.
DROP TABLE IF EXISTS teller_accounts;
DROP TABLE IF EXISTS teller_enrollments;
DROP TABLE IF EXISTS teller_sync;

-- One Plaid "item" per linked bank login. The access token is a long-lived
-- bearer credential, so it is encrypted at rest.
CREATE TABLE plaid_items (
    id                TEXT PRIMARY KEY, -- Plaid item_id
    institution       TEXT NOT NULL DEFAULT '',
    access_token_enc  TEXT NOT NULL,
    last_error        TEXT NOT NULL DEFAULT '',
    created_at        TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

-- Last-synced balance per account. kind mirrors manual_balances: depository /
-- investment accounts are 'cash', credit / loan accounts are 'liability'.
CREATE TABLE plaid_accounts (
    id            TEXT PRIMARY KEY, -- Plaid account_id
    item_id       TEXT NOT NULL REFERENCES plaid_items(id) ON DELETE CASCADE,
    institution   TEXT NOT NULL DEFAULT '',
    name          TEXT NOT NULL DEFAULT '',
    mask          TEXT NOT NULL DEFAULT '',
    kind          TEXT NOT NULL DEFAULT 'cash',
    currency      TEXT NOT NULL DEFAULT 'USD',
    balance_cents INTEGER NOT NULL DEFAULT 0,
    synced_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

CREATE TABLE plaid_sync (
    id           INTEGER PRIMARY KEY CHECK (id = 1),
    last_sync_at TEXT NOT NULL DEFAULT ''
);
