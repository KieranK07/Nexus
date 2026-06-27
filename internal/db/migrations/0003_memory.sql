-- 0003_memory: durable assistant memory (Phase 4).
-- Two pieces: a single bounded profile row (curated durable facts/preferences)
-- and an append-only notes table of timestamped observations. Prompt assembly
-- injects only the profile plus a few recent notes (token-budgeted), never the
-- whole history. The weekly summarizer folds old notes into the profile and
-- prunes the table so it never grows unbounded.

-- Single-row curated profile (id is pinned to 1).
CREATE TABLE memory_profile (
    id         INTEGER PRIMARY KEY CHECK (id = 1),
    data       TEXT NOT NULL DEFAULT '{}',  -- compact JSON, bounded in size
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
INSERT INTO memory_profile (id, data) VALUES (1, '{}');

-- Append-only observations. `pinned` notes are never auto-pruned; `kind`
-- distinguishes user-confirmed notes from system observations.
CREATE TABLE memory_notes (
    id      INTEGER PRIMARY KEY AUTOINCREMENT,
    ts      TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    content TEXT    NOT NULL,
    kind    TEXT    NOT NULL DEFAULT 'note',  -- note | observation
    pinned  INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX idx_memory_notes_ts ON memory_notes (ts);
