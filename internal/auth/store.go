package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
)

// ErrNoCredential is returned when no passkey has been enrolled yet.
var ErrNoCredential = errors.New("auth: no credential enrolled")

// ErrNoSession is returned when a session id is unknown or expired.
var ErrNoSession = errors.New("auth: session not found")

// Store is the SQLite-backed persistence layer for auth state.
type Store struct {
	db *sql.DB
}

// NewStore wraps a database handle.
func NewStore(db *sql.DB) *Store {
	return &Store{db: db}
}

// HasCredential reports whether the single passkey has been enrolled.
func (s *Store) HasCredential(ctx context.Context) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM webauthn_credential`).Scan(&n)
	return n > 0, err
}

// SaveEnrollment atomically stores the credential and the recovery-code hash.
// It fails if a credential already exists (single-credential invariant).
func (s *Store) SaveEnrollment(ctx context.Context, handle []byte, cred *webauthn.Credential, recoveryHash string) error {
	blob, err := json.Marshal(cred)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM webauthn_credential`).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return errors.New("auth: credential already enrolled")
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO webauthn_credential (id, user_handle, credential) VALUES (1, ?, ?)`,
		handle, string(blob)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO recovery_code (id, hash) VALUES (1, ?)`, recoveryHash); err != nil {
		return err
	}
	return tx.Commit()
}

// LoadUser returns the enrolled user (handle + credential) for WebAuthn flows.
func (s *Store) LoadUser(ctx context.Context) (*webauthnUser, error) {
	var handle []byte
	var blob string
	err := s.db.QueryRowContext(ctx,
		`SELECT user_handle, credential FROM webauthn_credential WHERE id = 1`).
		Scan(&handle, &blob)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoCredential
	}
	if err != nil {
		return nil, err
	}
	var cred webauthn.Credential
	if err := json.Unmarshal([]byte(blob), &cred); err != nil {
		return nil, err
	}
	return &webauthnUser{handle: handle, creds: []webauthn.Credential{cred}}, nil
}

// UpdateCredential persists mutated credential state (e.g. the sign counter)
// after a successful login.
func (s *Store) UpdateCredential(ctx context.Context, cred *webauthn.Credential) error {
	blob, err := json.Marshal(cred)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		`UPDATE webauthn_credential SET credential = ? WHERE id = 1`, string(blob))
	return err
}

// RecoveryHash returns the stored recovery hash and whether it has been used.
func (s *Store) RecoveryHash(ctx context.Context) (hash string, used bool, err error) {
	var usedAt sql.NullString
	err = s.db.QueryRowContext(ctx,
		`SELECT hash, used_at FROM recovery_code WHERE id = 1`).Scan(&hash, &usedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, ErrNoCredential
	}
	return hash, usedAt.Valid, err
}

// MarkRecoveryUsed flags the recovery code as consumed (single use).
func (s *Store) MarkRecoveryUsed(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE recovery_code SET used_at = strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id = 1 AND used_at IS NULL`)
	return err
}

// --- sessions ---

// Session is a persisted login session. The raw token is never stored; ID is
// its SHA-256.
type Session struct {
	ID         string
	CSRF       string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	AbsExpires time.Time
}

const sessTimeFmt = time.RFC3339Nano

func (s *Store) CreateSession(ctx context.Context, sess Session) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO session (id, csrf, created_at, expires_at, absolute_expires_at) VALUES (?, ?, ?, ?, ?)`,
		sess.ID, sess.CSRF,
		sess.CreatedAt.UTC().Format(sessTimeFmt),
		sess.ExpiresAt.UTC().Format(sessTimeFmt),
		sess.AbsExpires.UTC().Format(sessTimeFmt),
	)
	return err
}

func (s *Store) GetSession(ctx context.Context, id string) (Session, error) {
	var sess Session
	var created, expires, abs string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, csrf, created_at, expires_at, absolute_expires_at FROM session WHERE id = ?`, id).
		Scan(&sess.ID, &sess.CSRF, &created, &expires, &abs)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNoSession
	}
	if err != nil {
		return Session{}, err
	}
	sess.CreatedAt, _ = time.Parse(sessTimeFmt, created)
	sess.ExpiresAt, _ = time.Parse(sessTimeFmt, expires)
	sess.AbsExpires, _ = time.Parse(sessTimeFmt, abs)
	return sess, nil
}

func (s *Store) TouchSession(ctx context.Context, id string, expires time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE session SET expires_at = ? WHERE id = ?`, expires.UTC().Format(sessTimeFmt), id)
	return err
}

func (s *Store) DeleteSession(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM session WHERE id = ?`, id)
	return err
}

// DeleteExpiredSessions prunes sessions past their idle or absolute expiry.
func (s *Store) DeleteExpiredSessions(ctx context.Context) (int64, error) {
	now := time.Now().UTC().Format(sessTimeFmt)
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM session WHERE expires_at < ? OR absolute_expires_at < ?`, now, now)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
