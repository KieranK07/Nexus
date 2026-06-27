-- 0006_bank_mail: iCloud IMAP bank-email sync into net worth.

-- One settings row stores the IMAP connection, rule inputs, and sync cursor.
CREATE TABLE bank_mail_settings (
    id                    INTEGER PRIMARY KEY CHECK (id = 1),
    enabled               INTEGER NOT NULL DEFAULT 0,
    imap_host             TEXT    NOT NULL DEFAULT 'imap.mail.me.com',
    imap_port             INTEGER NOT NULL DEFAULT 993,
    username              TEXT    NOT NULL DEFAULT '',
    folder                TEXT    NOT NULL DEFAULT 'PNC',
    target_balance_label  TEXT    NOT NULL DEFAULT 'PNC Checking',
    opening_balance_cents INTEGER NOT NULL DEFAULT 0,
    amount_regex          TEXT    NOT NULL DEFAULT '',
    password_enc          TEXT    NOT NULL DEFAULT '',
    last_uid              INTEGER NOT NULL DEFAULT 0,
    last_sync_at          TEXT    NOT NULL DEFAULT '',
    created_at            TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at            TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

-- Processed messages are deduped by Message-ID so the checking balance only
-- changes once per bank email.
CREATE TABLE bank_mail_events (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    message_uid   INTEGER NOT NULL,
    message_id    TEXT    NOT NULL,
    from_addr     TEXT    NOT NULL DEFAULT '',
    subject       TEXT    NOT NULL DEFAULT '',
    received_at   TEXT    NOT NULL DEFAULT '',
    amount_cents  INTEGER NOT NULL DEFAULT 0,
    direction     INTEGER NOT NULL DEFAULT 0,
    raw_excerpt   TEXT    NOT NULL DEFAULT '',
    processed_at  TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE UNIQUE INDEX idx_bank_mail_events_message_id ON bank_mail_events (message_id);
CREATE INDEX idx_bank_mail_events_uid ON bank_mail_events (message_uid);
