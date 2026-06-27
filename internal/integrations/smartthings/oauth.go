// Package smartthings controls Samsung SmartThings devices (here: TP-Link Kasa
// plugs linked into SmartThings) through the SmartThings cloud REST API. It uses
// OAuth: the owner authorizes once in the browser, and the refresh token is
// stored ENCRYPTED at rest (AES-256-GCM via internal/crypto) and auto-refreshed.
// This is the persistent answer to Kasa's 2FA-blocked cloud login and the plugs
// being unreachable on the local LAN (they sit behind a second router).
//
// ponytail: the token manager / encrypted secrets repo here mirror the Google
// module's. Two providers don't justify a shared oauthkit yet — extract one if a
// third OAuth integration shows up (rule of three).
package smartthings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"

	"golang.org/x/oauth2"

	"nexus/internal/audit"
	"nexus/internal/crypto"
)

// secretName is the key under which the encrypted OAuth token JSON lives in the
// shared secrets table.
const secretName = "smartthings.oauth_token"

type connState string

const (
	stateDisconnected connState = "disconnected"
	stateConnected    connState = "connected"
	stateReconnect    connState = "reconnect"
)

var (
	errNotConnected = errors.New("smartthings: not connected")
	errReconnect    = errors.New("smartthings: reconnect required")
)

// manager owns the OAuth token: refresh token encrypted at rest, access tokens
// refreshed concurrency-safely under a single lock (at most one refresh for N
// concurrent callers). Tokens are never logged.
type manager struct {
	oauth *oauth2.Config
	repo  *secretsRepo
	audit *audit.Logger

	mu        sync.Mutex
	tok       *oauth2.Token
	reconnect bool
}

func newManager(oauth *oauth2.Config, repo *secretsRepo, auditor *audit.Logger) *manager {
	return &manager{oauth: oauth, repo: repo, audit: auditor}
}

func (m *manager) load(ctx context.Context) error {
	raw, ok, err := m.repo.get(ctx, secretName)
	if err != nil || !ok {
		return err
	}
	var tok oauth2.Token
	if err := json.Unmarshal([]byte(raw), &tok); err != nil {
		return err
	}
	m.mu.Lock()
	m.tok = &tok
	m.mu.Unlock()
	return nil
}

func (m *manager) state() connState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tok == nil || m.tok.RefreshToken == "" {
		return stateDisconnected
	}
	if m.reconnect {
		return stateReconnect
	}
	return stateConnected
}

// accessToken returns a valid access token, refreshing under the lock if needed.
func (m *manager) accessToken(ctx context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.tok == nil {
		return "", errNotConnected
	}
	if m.reconnect {
		return "", errReconnect
	}
	if m.tok.Valid() {
		return m.tok.AccessToken, nil
	}

	// Expired: refresh. SmartThings rotates the refresh token on each use; oauth2
	// captures the new one in the returned token, which we persist below.
	src := m.oauth.TokenSource(ctx, m.tok)
	nt, err := src.Token()
	if err != nil {
		if isInvalidGrant(err) {
			m.reconnect = true
			m.audit.LogEvent(ctx, audit.EventOAuthRevoked, "smartthings refresh rejected (invalid_grant)")
			return "", errReconnect
		}
		return "", err
	}
	m.tok = nt
	if err := m.persistLocked(ctx); err != nil {
		m.audit.LogEvent(ctx, audit.EventOAuthRefresh, "smartthings token refreshed (persist failed)")
		return nt.AccessToken, nil
	}
	m.audit.LogEvent(ctx, audit.EventOAuthRefresh, "smartthings token refreshed")
	return nt.AccessToken, nil
}

func (m *manager) exchange(ctx context.Context, code string) error {
	tok, err := m.oauth.Exchange(ctx, code)
	if err != nil {
		return err
	}
	if tok.RefreshToken == "" {
		return errors.New("smartthings did not return a refresh token")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tok = tok
	m.reconnect = false
	if err := m.persistLocked(ctx); err != nil {
		return err
	}
	m.audit.LogEvent(ctx, audit.EventOAuthConnect, "smartthings connected")
	return nil
}

func (m *manager) disconnect(ctx context.Context) error {
	m.mu.Lock()
	m.tok = nil
	m.reconnect = false
	m.mu.Unlock()
	if err := m.repo.del(ctx, secretName); err != nil {
		return err
	}
	m.audit.LogEvent(ctx, audit.EventOAuthDisconnect, "smartthings disconnected")
	return nil
}

func (m *manager) authURL(state string) string {
	return m.oauth.AuthCodeURL(state)
}

// persistLocked encrypts and stores the current token. Caller holds mu.
func (m *manager) persistLocked(ctx context.Context) error {
	blob, err := json.Marshal(m.tok)
	if err != nil {
		return err
	}
	return m.repo.set(ctx, secretName, string(blob))
}

func isInvalidGrant(err error) bool {
	var re *oauth2.RetrieveError
	if errors.As(err, &re) {
		return re.ErrorCode == "invalid_grant"
	}
	return false
}

// --- encrypted secrets repository (shared secrets table) ---

type secretsRepo struct {
	db     *sql.DB
	cipher *crypto.Cipher
}

func newSecretsRepo(db *sql.DB, cipher *crypto.Cipher) *secretsRepo {
	return &secretsRepo{db: db, cipher: cipher}
}

func (r *secretsRepo) get(ctx context.Context, name string) (string, bool, error) {
	var enc string
	err := r.db.QueryRowContext(ctx, `SELECT value FROM secrets WHERE name = ?`, name).Scan(&enc)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	plain, err := r.cipher.DecryptString(enc)
	if err != nil {
		return "", false, err
	}
	return plain, true, nil
}

func (r *secretsRepo) set(ctx context.Context, name, value string) error {
	enc, err := r.cipher.EncryptString(value)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx,
		`INSERT INTO secrets (name, value, updated_at) VALUES (?, ?, strftime('%Y-%m-%dT%H:%M:%fZ','now'))
		 ON CONFLICT(name) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		name, enc)
	return err
}

func (r *secretsRepo) del(ctx context.Context, name string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM secrets WHERE name = ?`, name)
	return err
}
