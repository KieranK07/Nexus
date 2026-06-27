package google

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"nexus/internal/audit"
	"nexus/internal/crypto"
	"nexus/internal/db"
)

func testManager(t *testing.T, tokenURL string) (*manager, *db.DB) {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	key, _ := crypto.NewKey()
	cipher, err := crypto.New(key)
	if err != nil {
		t.Fatalf("cipher: %v", err)
	}
	cfg := &oauth2.Config{
		ClientID:     "test-client",
		ClientSecret: "test-secret",
		RedirectURL:  "http://localhost/api/oauth/google/callback",
		Endpoint:     oauth2.Endpoint{TokenURL: tokenURL, AuthStyle: oauth2.AuthStyleInParams},
	}
	repo := newSecretsRepo(database.DB, cipher)
	return newManager(cfg, repo, audit.New(database.DB)), database
}

// TestEncryptionAtRest proves the refresh token is stored as AES-GCM ciphertext,
// not plaintext, and round-trips back through the cipher.
func TestEncryptionAtRest(t *testing.T) {
	mgr, database := testManager(t, "http://unused")

	const refresh = "1//super-secret-refresh-token-value"
	mgr.tok = &oauth2.Token{
		AccessToken:  "access-abc",
		RefreshToken: refresh,
		Expiry:       time.Now().Add(time.Hour),
	}
	if err := mgr.persistLocked(context.Background()); err != nil {
		t.Fatalf("persist: %v", err)
	}

	// Read the raw stored value straight from the table — it must be ciphertext.
	var stored string
	if err := database.QueryRow(`SELECT value FROM secrets WHERE name = ?`, secretName).Scan(&stored); err != nil {
		t.Fatalf("read secret: %v", err)
	}
	if strings.Contains(stored, refresh) {
		t.Fatal("refresh token found in PLAINTEXT in the secrets table")
	}
	if strings.Contains(stored, "access-abc") {
		t.Fatal("access token found in plaintext in the secrets table")
	}

	// And it decrypts back to the original token via the repo/cipher.
	raw, ok, err := mgr.repo.get(context.Background(), secretName)
	if err != nil || !ok {
		t.Fatalf("get: ok=%v err=%v", ok, err)
	}
	var got oauth2.Token
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.RefreshToken != refresh {
		t.Fatalf("decrypted refresh mismatch: %q", got.RefreshToken)
	}
}

// TestConcurrentRefreshHappensOnce proves that N concurrent callers hitting an
// expired token trigger exactly one refresh network call (no races, no
// double-spend of the refresh token).
func TestConcurrentRefreshHappensOnce(t *testing.T) {
	var hits int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&hits, 1)
		// Small delay widens the race window so a broken lock would be exposed.
		time.Sleep(20 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "fresh-access-token",
			"token_type":    "Bearer",
			"refresh_token": "rotated-refresh",
			"expires_in":    3600,
		})
	}))
	defer ts.Close()

	mgr, _ := testManager(t, ts.URL)
	mgr.tok = &oauth2.Token{
		AccessToken:  "stale",
		RefreshToken: "original-refresh",
		Expiry:       time.Now().Add(-time.Hour), // already expired → forces refresh
	}

	const n = 25
	var wg sync.WaitGroup
	errs := make([]error, n)
	toks := make([]string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			toks[i], errs[i] = mgr.accessToken(context.Background())
		}(i)
	}
	wg.Wait()

	if got := atomic.LoadInt64(&hits); got != 1 {
		t.Fatalf("expected exactly 1 refresh network call, got %d", got)
	}
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("caller %d errored: %v", i, errs[i])
		}
		if toks[i] != "fresh-access-token" {
			t.Fatalf("caller %d got stale token %q", i, toks[i])
		}
	}
}

// TestStateTransitions walks disconnected → connected → reconnect.
func TestStateTransitions(t *testing.T) {
	// Token server: first the exchange returns a refresh token; later a refresh
	// is rejected with invalid_grant (simulating revoked consent).
	var rejectRefresh atomic.Bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		grant := r.FormValue("grant_type")
		if grant == "refresh_token" && rejectRefresh.Load() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_grant"})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "access-1",
			"token_type":    "Bearer",
			"refresh_token": "refresh-1",
			"expires_in":    3600,
		})
	}))
	defer ts.Close()

	mgr, _ := testManager(t, ts.URL)

	if got := mgr.state(); got != stateDisconnected {
		t.Fatalf("initial state = %q, want disconnected", got)
	}

	if err := mgr.exchange(context.Background(), "auth-code"); err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if got := mgr.state(); got != stateConnected {
		t.Fatalf("after exchange state = %q, want connected", got)
	}

	// Force an expired access token and reject the refresh → reconnect state.
	rejectRefresh.Store(true)
	mgr.mu.Lock()
	mgr.tok.Expiry = time.Now().Add(-time.Hour)
	mgr.mu.Unlock()

	if _, err := mgr.accessToken(context.Background()); err == nil {
		t.Fatal("expected reconnect error after invalid_grant")
	}
	if got := mgr.state(); got != stateReconnect {
		t.Fatalf("after invalid_grant state = %q, want reconnect", got)
	}
}

// TestStateConsumeSingleUse proves OAuth state tokens are single-use and expire.
func TestStateConsumeSingleUse(t *testing.T) {
	st := newStateStore(time.Minute)
	tok, err := st.issue()
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if !st.consume(tok) {
		t.Fatal("first consume should succeed")
	}
	if st.consume(tok) {
		t.Fatal("second consume should fail (replay)")
	}
	if st.consume("never-issued") {
		t.Fatal("unknown state should fail")
	}

	expired := newStateStore(0)
	tok2, _ := expired.issue()
	time.Sleep(2 * time.Millisecond)
	if expired.consume(tok2) {
		t.Fatal("expired state should fail")
	}
}
