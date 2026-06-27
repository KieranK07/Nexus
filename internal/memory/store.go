// Package memory is Nexus's compact, token-efficient assistant memory. It holds
// a single bounded profile (durable facts/preferences about the owner) plus an
// append-only notes table of timestamped observations. Prompt assembly injects
// only a small, budgeted slice into the system prompt — never the whole history
// (see assemble.go). The weekly summarizer folds old notes into the profile and
// prunes the table so storage stays bounded (see Summarize in the assistant
// module).
package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
)

// Bounds that keep the profile small enough to inject cheaply every request.
const (
	MaxFacts       = 24
	MaxPreferences = 24
	maxSummaryLen  = 600
)

// Profile is the curated, durable picture of the owner. It is stored as compact
// JSON in the single-row memory_profile table and is bounded in size.
type Profile struct {
	Summary     string   `json:"summary,omitempty"`
	Facts       []string `json:"facts,omitempty"`
	Preferences []string `json:"preferences,omitempty"`
}

// Note is one timestamped observation.
type Note struct {
	ID      int64  `json:"id"`
	TS      string `json:"ts"`
	Content string `json:"content"`
	Kind    string `json:"kind"`
	Pinned  bool   `json:"pinned"`
}

// Store is the persistence layer for profile + notes.
type Store struct {
	db *sql.DB
}

// New returns a Store backed by db.
func New(db *sql.DB) *Store { return &Store{db: db} }

// Profile reads and decodes the curated profile.
func (s *Store) Profile(ctx context.Context) (Profile, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT data FROM memory_profile WHERE id = 1`).Scan(&raw)
	if err != nil {
		return Profile{}, err
	}
	var p Profile
	if strings.TrimSpace(raw) == "" {
		return p, nil
	}
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return Profile{}, err
	}
	return p, nil
}

// SaveProfile bounds and persists the profile (newest-wins truncation).
func (s *Store) SaveProfile(ctx context.Context, p Profile) error {
	p = bound(p)
	blob, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		`UPDATE memory_profile SET data = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id = 1`,
		string(blob))
	return err
}

// bound trims the profile to its documented caps so it can never grow without
// limit and blow the injection budget.
func bound(p Profile) Profile {
	if len(p.Summary) > maxSummaryLen {
		p.Summary = strings.TrimSpace(p.Summary[:maxSummaryLen])
	}
	if len(p.Facts) > MaxFacts {
		p.Facts = p.Facts[len(p.Facts)-MaxFacts:]
	}
	if len(p.Preferences) > MaxPreferences {
		p.Preferences = p.Preferences[len(p.Preferences)-MaxPreferences:]
	}
	return p
}

// AddNote appends an observation. kind defaults to "note".
func (s *Store) AddNote(ctx context.Context, content, kind string, pinned bool) (Note, error) {
	content = strings.TrimSpace(content)
	if kind == "" {
		kind = "note"
	}
	pin := 0
	if pinned {
		pin = 1
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO memory_notes (content, kind, pinned) VALUES (?, ?, ?)`,
		content, kind, pin)
	if err != nil {
		return Note{}, err
	}
	id, _ := res.LastInsertId()
	return Note{ID: id, Content: content, Kind: kind, Pinned: pinned}, nil
}

// RecentNotes returns up to limit notes, newest first.
func (s *Store) RecentNotes(ctx context.Context, limit int) ([]Note, error) {
	return s.queryNotes(ctx,
		`SELECT id, ts, content, kind, pinned FROM memory_notes ORDER BY id DESC LIMIT ?`, limit)
}

// AllNotes returns every note, oldest first (used by the summarizer).
func (s *Store) AllNotes(ctx context.Context) ([]Note, error) {
	return s.queryNotes(ctx,
		`SELECT id, ts, content, kind, pinned FROM memory_notes ORDER BY id ASC`)
}

// CountNotes returns the total number of notes.
func (s *Store) CountNotes(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM memory_notes`).Scan(&n)
	return n, err
}

// PruneUnpinned keeps the newest `keep` notes and deletes older UNPINNED ones,
// returning the number deleted. Pinned notes are always retained.
func (s *Store) PruneUnpinned(ctx context.Context, keep int) (int, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM memory_notes
		  WHERE pinned = 0
		    AND id NOT IN (SELECT id FROM memory_notes ORDER BY id DESC LIMIT ?)`,
		keep)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func (s *Store) queryNotes(ctx context.Context, query string, args ...any) ([]Note, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Note
	for rows.Next() {
		var n Note
		var pin int
		if err := rows.Scan(&n.ID, &n.TS, &n.Content, &n.Kind, &pin); err != nil {
			return nil, err
		}
		n.Pinned = pin == 1
		out = append(out, n)
	}
	return out, rows.Err()
}
