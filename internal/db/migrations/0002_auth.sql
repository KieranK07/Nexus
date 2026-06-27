-- 0002_auth: WebAuthn credential, recovery code, and sessions.
-- Nexus is single-user: at most ONE credential and ONE recovery code ever
-- exist, enforced by a fixed primary key (id = 1) with a CHECK constraint.

-- The single registered passkey. credential is the JSON-serialized
-- webauthn.Credential (public key + sign counter + flags); none of it is
-- secret, so it is stored in the clear. user_handle is the opaque WebAuthn
-- user id (random, not displayed).
CREATE TABLE webauthn_credential (
    id          INTEGER PRIMARY KEY CHECK (id = 1),
    user_handle BLOB NOT NULL,
    credential  TEXT NOT NULL,
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

-- The single one-time recovery code. Only the Argon2id hash is stored; the
-- plaintext is shown once at enrollment and never persisted. used_at is set
-- when the code is redeemed (single use).
CREATE TABLE recovery_code (
    id         INTEGER PRIMARY KEY CHECK (id = 1),
    hash       TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    used_at    TEXT
);

-- Active sessions. id is the SHA-256 (hex) of the opaque session token held in
-- the cookie — the raw token is never stored, so a DB read cannot reconstruct a
-- valid cookie. csrf is the per-session synchronizer token. Sessions have both
-- a sliding idle expiry (expires_at) and a hard cap (absolute_expires_at).
CREATE TABLE session (
    id                  TEXT PRIMARY KEY,
    csrf                TEXT NOT NULL,
    created_at          TEXT NOT NULL,
    expires_at          TEXT NOT NULL,
    absolute_expires_at TEXT NOT NULL
);

CREATE INDEX idx_session_expires ON session (expires_at);
