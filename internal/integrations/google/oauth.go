package google

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"nexus/internal/audit"
	"nexus/internal/crypto"
)

// secretName is the key under which the encrypted OAuth token JSON is stored in
// the secrets table.
const secretName = "google.oauth_token"

// connState is the connection status surfaced to the dashboard.
type connState string

const (
	stateDisconnected connState = "disconnected" // no token stored
	stateConnected    connState = "connected"    // usable token
	stateReconnect    connState = "reconnect"    // token revoked/expired — user must reconnect
)

// Sentinel errors distinguish "never connected" and "needs reconnect" (both
// non-transient, surfaced as UI states) from transient API errors (which cause
// the dashboard to skip+log the card).
var (
	errNotConnected = errors.New("google: not connected")
	errReconnect    = errors.New("google: reconnect required")
)

// manager owns the OAuth token: it stores the refresh token ENCRYPTED at rest
// (AES-256-GCM via internal/crypto) and refreshes access tokens in a
// concurrency-safe way. Tokens are never logged.
type manager struct {
	oauth *oauth2.Config
	repo  *secretsRepo
	audit *audit.Logger

	// mu serializes all token reads/refreshes. Holding it across the refresh
	// network call guarantees AT MOST ONE refresh happens for N concurrent
	// callers: the first refreshes, the rest then observe the fresh token. For a
	// single user/provider this is simpler and just as correct as singleflight,
	// with no risk of double-spending the (single-use rotated) refresh token.
	mu        sync.Mutex
	tok       *oauth2.Token
	reconnect bool
}

func newManager(oauth *oauth2.Config, repo *secretsRepo, auditor *audit.Logger) *manager {
	return &manager{oauth: oauth, repo: repo, audit: auditor}
}

// load reads and decrypts any stored token at startup.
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

// state returns the current connection status.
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

	// Expired: refresh. oauth2 preserves the existing refresh token if Google
	// doesn't return a new one, and rotates it if it does.
	src := m.oauth.TokenSource(ctx, m.tok)
	nt, err := src.Token()
	if err != nil {
		if isInvalidGrant(err) {
			// Consent revoked / refresh token dead → require reconnect. Do not
			// retry-spam; the UI shows a reconnect state until the user acts.
			m.reconnect = true
			m.audit.LogEvent(ctx, audit.EventOAuthRevoked, "google refresh rejected (invalid_grant)")
			return "", errReconnect
		}
		// Transient (network/5xx) — caller treats as a skippable error.
		return "", err
	}
	m.tok = nt
	if err := m.persistLocked(ctx); err != nil {
		// Persist failure is non-fatal for this request; log via audit fallback.
		m.audit.LogEvent(ctx, audit.EventOAuthRefresh, "google token refreshed (persist failed)")
		return nt.AccessToken, nil
	}
	m.audit.LogEvent(ctx, audit.EventOAuthRefresh, "google token refreshed")
	return nt.AccessToken, nil
}

// exchange completes the authorization-code flow and stores the token.
func (m *manager) exchange(ctx context.Context, code string) error {
	tok, err := m.oauth.Exchange(ctx, code)
	if err != nil {
		return err
	}
	if tok.RefreshToken == "" {
		// Without offline access we can't refresh; force the consent prompt next
		// time. This usually means the account previously granted consent.
		return errors.New("google did not return a refresh token; reconnect with consent")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tok = tok
	m.reconnect = false
	if err := m.persistLocked(ctx); err != nil {
		return err
	}
	m.audit.LogEvent(ctx, audit.EventOAuthConnect, "google connected")
	return nil
}

// disconnect best-effort revokes the token at Google and deletes it locally.
func (m *manager) disconnect(ctx context.Context) error {
	m.mu.Lock()
	tok := m.tok
	m.tok = nil
	m.reconnect = false
	m.mu.Unlock()

	if tok != nil {
		revokeToken(ctx, tok) // best effort; ignore result
	}
	if err := m.repo.del(ctx, secretName); err != nil {
		return err
	}
	m.audit.LogEvent(ctx, audit.EventOAuthDisconnect, "google disconnected")
	return nil
}

// authURL builds the consent URL. AccessTypeOffline requests a refresh token;
// ApprovalForce (prompt=consent) ensures one is re-issued on reconnect.
func (m *manager) authURL(state string) string {
	return m.oauth.AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.ApprovalForce)
}

// persistLocked encrypts and stores the current token. Caller must hold mu.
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

// --- encrypted secrets repository (secrets table) ---

type secretsRepo struct {
	db     *sql.DB
	cipher *crypto.Cipher
}

func newSecretsRepo(db *sql.DB, cipher *crypto.Cipher) *secretsRepo {
	return &secretsRepo{db: db, cipher: cipher}
}

// get returns the decrypted value for name (ok=false when absent).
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

// set encrypts and upserts the value for name.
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

// revokeToken posts to Google's revocation endpoint (best effort).
func revokeToken(ctx context.Context, tok *oauth2.Token) {
	t := tok.RefreshToken
	if t == "" {
		t = tok.AccessToken
	}
	if t == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = postForm(ctx, "https://oauth2.googleapis.com/revoke", map[string]string{"token": t})
}
