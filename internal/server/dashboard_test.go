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

	"github.com/go-chi/chi/v5"

	"nexus/internal/audit"
	"nexus/internal/auth"
	"nexus/internal/config"
	"nexus/internal/db"
	"nexus/internal/integrations"
)

// fakeModule is a test integrations.Module whose Data behavior is configurable.
type fakeModule struct {
	name string
	data func(ctx context.Context) (any, error)
}

func (m *fakeModule) Name() string        { return m.name }
func (m *fakeModule) Routes(_ chi.Router) {}
func (m *fakeModule) Data(ctx context.Context) (any, error) {
	return m.data(ctx)
}

// TestDashboardSkipsSlowModule proves one slow/hanging module's Data call is
// skipped (honoring its context timeout) without blanking or hanging the
// dashboard, and a healthy module still renders.
func TestDashboardSkipsSlowModule(t *testing.T) {
	// Shorten the per-module timeout for the test and restore it after.
	orig := moduleTimeout
	moduleTimeout = 50 * time.Millisecond
	t.Cleanup(func() { moduleTimeout = orig })

	registry := integrations.NewRegistry()
	registry.Register(&fakeModule{
		name: "fast",
		data: func(_ context.Context) (any, error) {
			return integrations.Card{Title: "Fast", Label: "FAST"}, nil
		},
	})
	registry.Register(&fakeModule{
		name: "slow",
		data: func(ctx context.Context) (any, error) {
			// Block until the context times out — simulates a hung Google call.
			<-ctx.Done()
			return nil, ctx.Err()
		},
	})

	srv, withSession := newTestServerWith(t, registry)

	req := httptest.NewRequest("GET", "/api/dashboard", nil)
	withSession(req)
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	go func() { srv.ServeHTTP(rec, req); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("dashboard hung on a slow module")
	}

	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", rec.Code)
	}
	var resp dashboardResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	names := map[string]bool{}
	for _, m := range resp.Modules {
		names[m.Name] = true
	}
	if !names["fast"] {
		t.Error("healthy module should still render")
	}
	if names["slow"] {
		t.Error("slow module should have been skipped")
	}
}

// newTestServerWith builds a server with the given registry and a forged session
// (mirrors newTestServer but lets the caller supply modules).
func newTestServerWith(t *testing.T, registry *integrations.Registry) (*Server, func(r *http.Request)) {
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

	srv := New(&config.Config{Port: 8765, RPID: "localhost", Origin: "http://localhost:8765"}, auditor, authSvc, registry, nil)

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
