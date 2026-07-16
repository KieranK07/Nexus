package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"nexus/internal/audit"
	"nexus/internal/auth"
	"nexus/internal/config"
	"nexus/internal/db"
	"nexus/internal/integrations"

	"github.com/go-chi/chi/v5"
)

// testModule is a trivial integrations.Module used to exercise the
// registry→dashboard→routes seam without pulling in a shipped package.
type testModule struct{ name string }

func (m testModule) Name() string { return m.name }
func (m testModule) Routes(r chi.Router) {
	r.Get("/ping", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
}
func (m testModule) Data(context.Context) (any, error) {
	return integrations.Card{Title: m.name, Label: m.name}, nil
}

// newTestServer builds a server with the stub registry and returns it plus a
// helper that forges a valid session cookie (bypassing the WebAuthn ceremony,
// which needs a real authenticator).
func newTestServer(t *testing.T) (*Server, func(r *http.Request)) {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	auditor := audit.New(database.DB)
	authSvc, err := auth.NewService(auth.Config{
		RPID: "localhost", Origin: "http://localhost:8765", DisplayName: "Nexus Test",
	}, auth.NewStore(database.DB), auditor)
	if err != nil {
		t.Fatalf("auth: %v", err)
	}

	registry := integrations.NewRegistry()
	registry.Register(testModule{name: "overview"})
	registry.Register(testModule{name: "diagnostics"})

	srv := New(&config.Config{Port: 8765, RPID: "localhost", Origin: "http://localhost:8765"}, auditor, authSvc, registry, nil)

	// Forge a session by inserting a row directly and returning a func that
	// attaches the matching cookie. id is sha256(token), matching the server.
	token := "test-session-token"
	sum := sha256.Sum256([]byte(token))
	id := hex.EncodeToString(sum[:])
	now := time.Now().UTC()
	_, err = database.Exec(
		`INSERT INTO session (id, csrf, created_at, expires_at, absolute_expires_at) VALUES (?, ?, ?, ?, ?)`,
		id, "test-csrf",
		now.Format(time.RFC3339Nano),
		now.Add(time.Hour).Format(time.RFC3339Nano),
		now.Add(12*time.Hour).Format(time.RFC3339Nano),
	)
	if err != nil {
		t.Fatalf("insert session: %v", err)
	}
	withSession := func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: "nexus_session", Value: token})
	}
	return srv, withSession
}

func TestDashboardRequiresSession(t *testing.T) {
	srv, _ := newTestServer(t)
	req := httptest.NewRequest("GET", "/api/dashboard", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("want 401 without session, got %d", rec.Code)
	}
}

func TestDashboardRendersRegistryModules(t *testing.T) {
	srv, withSession := newTestServer(t)
	req := httptest.NewRequest("GET", "/api/dashboard", nil)
	withSession(req)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	var resp dashboardResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Greeting.Line == "" {
		t.Error("expected a greeting line")
	}
	if len(resp.Ticker) == 0 {
		t.Error("expected ticker items")
	}
	// Both stub modules must appear — this is the registry→dashboard seam.
	names := map[string]bool{}
	for _, m := range resp.Modules {
		names[m.Name] = true
	}
	for _, want := range []string{"overview", "diagnostics"} {
		if !names[want] {
			t.Errorf("expected module %q in dashboard, got %v", want, names)
		}
	}
}

func TestModuleRoutesMounted(t *testing.T) {
	srv, withSession := newTestServer(t)
	req := httptest.NewRequest("GET", "/api/overview/ping", nil)
	withSession(req)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("module route want 200, got %d", rec.Code)
	}
}

func TestHealthzPublic(t *testing.T) {
	srv, _ := newTestServer(t)
	req := httptest.NewRequest("GET", "/healthz", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("healthz want 200, got %d", rec.Code)
	}
}
