-- 0005_phase6: Habits, Tasks/Blockers, Weekly Review, and Nutrition modules.
-- One migration for all four (Phase 6). Derived values (habit streaks, task
-- stuck-days) are computed at read time, not stored.

-- --- Habits ---------------------------------------------------------------
-- A habit is either a toggle (done/not) or a count toward a daily target.
CREATE TABLE habits (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    name       TEXT    NOT NULL,
    category   TEXT    NOT NULL DEFAULT '',
    type       TEXT    NOT NULL CHECK (type IN ('toggle', 'count')),
    target     INTEGER NOT NULL DEFAULT 1, -- daily target for count types
    sort_order INTEGER NOT NULL DEFAULT 0,
    active     INTEGER NOT NULL DEFAULT 1, -- soft-delete flag
    created_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

-- One log row per habit per calendar date (value 0/1 for toggle, n for count).
CREATE TABLE habit_logs (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    habit_id   INTEGER NOT NULL REFERENCES habits (id) ON DELETE CASCADE,
    date       TEXT    NOT NULL, -- YYYY-MM-DD, owner's local day
    value      INTEGER NOT NULL DEFAULT 0,
    created_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE UNIQUE INDEX idx_habit_logs_habit_date ON habit_logs (habit_id, date);

-- --- Tasks / Blockers -----------------------------------------------------
-- A simple flat list (no kanban). stuck_days is derived at read time from
-- updated_at when status='blocked', so it is not stored here.
CREATE TABLE tasks (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    title       TEXT    NOT NULL,
    description TEXT    NOT NULL DEFAULT '',
    priority    TEXT    NOT NULL DEFAULT 'warm' CHECK (priority IN ('hot', 'warm', 'cool')),
    owner       TEXT    NOT NULL DEFAULT 'You',
    status      TEXT    NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'done', 'blocked')),
    due_date    TEXT, -- nullable YYYY-MM-DD
    created_at  TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at  TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    done_at     TEXT  -- nullable
);
CREATE INDEX idx_tasks_status ON tasks (status);

-- --- Weekly Review --------------------------------------------------------
-- Exactly one review per ISO (year, week). Auto-created empty, auto-saved,
-- then sealed read-only.
CREATE TABLE reviews (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    year            INTEGER NOT NULL,
    week_number     INTEGER NOT NULL,
    wins            TEXT    NOT NULL DEFAULT '',
    what_slipped    TEXT    NOT NULL DEFAULT '',
    open_loops      TEXT    NOT NULL DEFAULT '',
    follow_ups      TEXT    NOT NULL DEFAULT '',
    content_shipped TEXT    NOT NULL DEFAULT '',
    health_pattern  TEXT    NOT NULL DEFAULT '',
    next_week_top3  TEXT    NOT NULL DEFAULT '',
    sealed          INTEGER NOT NULL DEFAULT 0,
    created_at      TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at      TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE UNIQUE INDEX idx_reviews_year_week ON reviews (year, week_number);

-- --- Nutrition ------------------------------------------------------------
-- A plain meal log: free-text description, optional self-entered numbers. No
-- targets, no goals. `date` is the owner's local day, derived from logged_at
-- by the app at insert time, kept for cheap per-day queries.
CREATE TABLE meals (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    logged_at   TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    description TEXT    NOT NULL,
    calories    INTEGER, -- nullable, optional
    protein_g   INTEGER, -- nullable, optional
    date        TEXT    NOT NULL -- YYYY-MM-DD
);
CREATE INDEX idx_meals_date ON meals (date);
