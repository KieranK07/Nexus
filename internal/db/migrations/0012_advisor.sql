-- 0012_advisor: the ADVISOR tab — a financial-advisor chat on the Claude
-- subscription (claude -p), long-term memory, and the planning inputs the
-- snapshot needs. Accounts, holdings, balances, and snapshots are NOT duplicated:
-- the advisor reads the net-worth tables directly. Money is integer cents,
-- percentages are integer basis points (no floats in storage).

-- Plaid already returns these; they were just dropped on the floor. subtype
-- (roth, ira, 401k, brokerage, savings, credit card, ...) drives the
-- tax-advantaged vs taxable split; cost basis is NULL when Plaid doesn't know it.
-- Both fill on the next Plaid sync.
ALTER TABLE plaid_accounts ADD COLUMN subtype TEXT NOT NULL DEFAULT '';
ALTER TABLE plaid_holdings ADD COLUMN cost_basis_cents INTEGER;

-- Owner annotations per account. account_ref is 'plaid:<account_id>',
-- 'manual:<manual_balances.id>' or 'holdings:<holdings.label>' (manually-entered
-- positions grouped by their label). Empty account_type / tax_treatment mean
-- "derive it from Plaid's subtype".
CREATE TABLE account_labels (
    account_ref   TEXT PRIMARY KEY,
    purpose       TEXT    NOT NULL DEFAULT '',  -- e.g. "Austria trip, June 2027"
    earmarked     INTEGER NOT NULL DEFAULT 0,   -- 1 = short-term money, never invest
    account_type  TEXT    NOT NULL DEFAULT ''
        CHECK (account_type IN ('', 'cash', 'brokerage', 'retirement', 'crypto', 'credit', 'loan')),
    tax_treatment TEXT    NOT NULL DEFAULT ''
        CHECK (tax_treatment IN ('', 'taxable', 'roth', 'tax_deferred', 'hsa', '529')),
    updated_at    TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE TABLE income (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    source       TEXT    NOT NULL,
    amount_cents INTEGER NOT NULL,
    frequency    TEXT    NOT NULL
        CHECK (frequency IN ('weekly', 'biweekly', 'semimonthly', 'monthly', 'yearly', 'once')),
    start_date   TEXT    NOT NULL DEFAULT '',  -- YYYY-MM-DD, '' = open
    end_date     TEXT    NOT NULL DEFAULT '',
    notes        TEXT    NOT NULL DEFAULT '',
    created_at   TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at   TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

-- current_cents overrides the linked account's balance for goals that aren't a
-- balance (e.g. "Roth contributions this year").
CREATE TABLE goals (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    name          TEXT    NOT NULL,
    target_cents  INTEGER NOT NULL,
    target_date   TEXT    NOT NULL DEFAULT '',  -- YYYY-MM-DD
    account_ref   TEXT    NOT NULL DEFAULT '',
    priority      INTEGER NOT NULL DEFAULT 2 CHECK (priority BETWEEN 1 AND 3), -- 1 high
    current_cents INTEGER,
    notes         TEXT    NOT NULL DEFAULT '',
    created_at    TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at    TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

-- account_ref '' = the whole invested portfolio. key is a ticker (VXUS) or an
-- asset class (us_equity, intl_equity, bonds, gold, crypto, real_estate, cash).
CREATE TABLE target_allocations (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    account_ref TEXT    NOT NULL DEFAULT '',
    key         TEXT    NOT NULL,
    target_bp   INTEGER NOT NULL CHECK (target_bp BETWEEN 0 AND 10000),
    created_at  TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE UNIQUE INDEX idx_target_allocations_ref_key ON target_allocations (account_ref, key);

-- One row per advisor chat. session_id is the current Claude Code session the
-- next turn --resumes; '' means start a fresh session with injected memory.
CREATE TABLE advisor_conversations (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    title        TEXT    NOT NULL DEFAULT '',
    kind         TEXT    NOT NULL DEFAULT 'chat' CHECK (kind IN ('chat', 'checkin')),
    session_id   TEXT    NOT NULL DEFAULT '',
    session_msgs INTEGER NOT NULL DEFAULT 0,  -- messages in the current session
    created_at   TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at   TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

-- context: on a user message, the exact memory block injected with it (shown in
-- the context drawer). events: on an assistant message, a JSON array of fact
-- chips and tool calls, so they re-render on reload.
CREATE TABLE advisor_messages (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    conversation_id INTEGER NOT NULL REFERENCES advisor_conversations (id) ON DELETE CASCADE,
    role            TEXT    NOT NULL CHECK (role IN ('user', 'assistant')),
    content         TEXT    NOT NULL DEFAULT '',
    context         TEXT    NOT NULL DEFAULT '',
    events          TEXT    NOT NULL DEFAULT '[]',
    model           TEXT    NOT NULL DEFAULT '',
    created_at      TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX idx_advisor_messages_conv ON advisor_messages (conversation_id, id);

-- Durable advisor memory. An update supersedes (old row keeps its content and
-- points at the new one); forget sets forgotten_at so the chip can undo it.
-- Active = superseded_by IS NULL AND forgotten_at IS NULL. superseded_by is a
-- plain integer, not an FK, so deleting the newer fact can't resurrect the old.
CREATE TABLE advisor_facts (
    id                     INTEGER PRIMARY KEY AUTOINCREMENT,
    category               TEXT    NOT NULL CHECK (category IN
        ('goal', 'preference', 'risk_tolerance', 'decision', 'life_event', 'tax', 'income', 'constraint')),
    content                TEXT    NOT NULL,
    source_conversation_id INTEGER REFERENCES advisor_conversations (id) ON DELETE SET NULL,
    created_at             TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at             TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    superseded_by          INTEGER,
    forgotten_at           TEXT
);

-- What each conversation discussed and decided, written by a cheap Sonnet call
-- when it goes idle or long. through_message_id is the last message folded in.
CREATE TABLE conversation_summaries (
    id                 INTEGER PRIMARY KEY AUTOINCREMENT,
    conversation_id    INTEGER NOT NULL REFERENCES advisor_conversations (id) ON DELETE CASCADE,
    summary            TEXT    NOT NULL,
    through_message_id INTEGER NOT NULL,
    created_at         TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX idx_conversation_summaries_conv ON conversation_summaries (conversation_id, id);

-- Full-text index over summaries, so older ones matching the current question
-- can be injected. External-content table kept in sync by triggers.
CREATE VIRTUAL TABLE conversation_summaries_fts USING fts5 (
    summary, content = 'conversation_summaries', content_rowid = 'id'
);
CREATE TRIGGER conversation_summaries_ai AFTER INSERT ON conversation_summaries BEGIN
    INSERT INTO conversation_summaries_fts (rowid, summary) VALUES (new.id, new.summary);
END;
CREATE TRIGGER conversation_summaries_ad AFTER DELETE ON conversation_summaries BEGIN
    INSERT INTO conversation_summaries_fts (conversation_summaries_fts, rowid, summary)
        VALUES ('delete', old.id, old.summary);
END;

CREATE TABLE advisor_settings (
    id              INTEGER PRIMARY KEY CHECK (id = 1),
    sonnet_fallback INTEGER NOT NULL DEFAULT 1,  -- answer with Sonnet when Opus is limited
    web_search      INTEGER NOT NULL DEFAULT 0,  -- expose the CLI's WebSearch tool
    updated_at      TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
INSERT INTO advisor_settings (id) VALUES (1);
