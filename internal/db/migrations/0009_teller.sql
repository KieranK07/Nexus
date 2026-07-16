-- Switch bank sync from the paid SimpleFIN Bridge to the free Teller.io.
-- SimpleFIN's tables (migration 0008) are dropped; Teller replaces them.
DROP TABLE IF EXISTS simplefin_accounts;
DROP TABLE IF EXISTS simplefin_settings;

-- One Teller "enrollment" per linked bank login. The access token is a bearer
-- credential (HTTP Basic username), so it is encrypted at rest.
CREATE TABLE teller_enrollments (
    id                TEXT PRIMARY KEY, -- Teller enrollment id (enr_...)
    institution       TEXT NOT NULL DEFAULT '',
    access_token_enc  TEXT NOT NULL,
    last_error        TEXT NOT NULL DEFAULT '',
    created_at        TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

-- Last-synced balance per account. kind mirrors manual_balances: depository
-- accounts are 'cash', credit/loan accounts are 'liability'.
CREATE TABLE teller_accounts (
    id            TEXT PRIMARY KEY, -- Teller account id (acc_...)
    enrollment_id TEXT NOT NULL REFERENCES teller_enrollments(id) ON DELETE CASCADE,
    institution   TEXT NOT NULL DEFAULT '',
    name          TEXT NOT NULL DEFAULT '',
    last_four     TEXT NOT NULL DEFAULT '',
    kind          TEXT NOT NULL DEFAULT 'cash',
    currency      TEXT NOT NULL DEFAULT 'USD',
    balance_cents INTEGER NOT NULL DEFAULT 0,
    synced_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

CREATE TABLE teller_sync (
    id           INTEGER PRIMARY KEY CHECK (id = 1),
    last_sync_at TEXT NOT NULL DEFAULT ''
);
