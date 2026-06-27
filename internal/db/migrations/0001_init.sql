-- 0001_init: foundational tables for Phase 0.
-- Auth, integration, and module tables are added by their own phase migrations.

-- Append-only audit log (fms-admin style). Never UPDATE/DELETE rows here.
CREATE TABLE audit_log (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    ts         TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    event      TEXT    NOT NULL,   -- e.g. auth.login, oauth.refresh, claude.call
    actor      TEXT    NOT NULL DEFAULT 'system',
    detail     TEXT    NOT NULL DEFAULT '',  -- JSON or free text, no secrets
    ip         TEXT    NOT NULL DEFAULT ''
);

CREATE INDEX idx_audit_log_ts ON audit_log (ts);
CREATE INDEX idx_audit_log_event ON audit_log (event);

-- Generic encrypted key/value store for app-level secrets that aren't tied to
-- a specific integration table (values encrypted at rest via internal/crypto).
CREATE TABLE secrets (
    name       TEXT PRIMARY KEY,
    value      TEXT NOT NULL,   -- base64 AES-GCM ciphertext
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
