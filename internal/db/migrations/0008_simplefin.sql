-- SimpleFIN Bridge sync: the encrypted access URL (it embeds basic-auth
-- credentials) plus the last-synced balance per linked account.

CREATE TABLE simplefin_settings (
    id             INTEGER PRIMARY KEY CHECK (id = 1),
    access_url_enc TEXT NOT NULL DEFAULT '',
    last_sync_at   TEXT NOT NULL DEFAULT '',
    last_error     TEXT NOT NULL DEFAULT '',
    created_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    updated_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

CREATE TABLE simplefin_accounts (
    id            TEXT PRIMARY KEY, -- SimpleFIN account id
    org_name      TEXT NOT NULL DEFAULT '',
    name          TEXT NOT NULL DEFAULT '',
    currency      TEXT NOT NULL DEFAULT 'USD',
    balance_cents INTEGER NOT NULL DEFAULT 0,
    balance_date  TEXT NOT NULL DEFAULT '',
    synced_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
