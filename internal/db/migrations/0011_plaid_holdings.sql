-- Per-security investment positions for brokerage items (e.g. Robinhood),
-- pulled from Plaid's /investments/holdings/get. Replace-all per item on each
-- sync, like plaid_accounts. Best-effort: items whose institution doesn't
-- support (or didn't consent to) the investments product simply have no rows.
CREATE TABLE plaid_holdings (
    item_id     TEXT    NOT NULL REFERENCES plaid_items(id) ON DELETE CASCADE,
    account_id  TEXT    NOT NULL,
    institution TEXT    NOT NULL DEFAULT '',
    ticker      TEXT    NOT NULL DEFAULT '',
    name        TEXT    NOT NULL DEFAULT '',
    qty         TEXT    NOT NULL DEFAULT '',
    price_cents INTEGER NOT NULL DEFAULT 0,
    value_cents INTEGER NOT NULL DEFAULT 0,
    close_cents INTEGER NOT NULL DEFAULT 0,
    currency    TEXT    NOT NULL DEFAULT 'USD',
    synced_at   TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

CREATE INDEX idx_plaid_holdings_account ON plaid_holdings(account_id);
