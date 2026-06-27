package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"nexus/internal/audit"
	"nexus/internal/claude"
	"nexus/internal/db"
	"nexus/internal/integrations"
	"nexus/internal/integrations/assistant"
	"nexus/internal/memory"
)

// TestAssistantCardAndMorningDegrade wires the assistant module with an
// unavailable Claude (no API key) through the real router and verifies that:
//   - the "claude" card appears on /api/dashboard with available=false, and
//   - GET /api/claude/morning degrades gracefully (available=false, a fallback
//     message, never a crash or blank).
func TestAssistantCardAndMorningDegrade(t *testing.T) {
	memDB, err := db.Open(filepath.Join(t.TempDir(), "mem.db"))
	if err != nil {
		t.Fatalf("open mem db: %v", err)
	}
	t.Cleanup(func() { _ = memDB.Close() })

	reg := integrations.NewRegistry()
	reg.Register(assistant.New(assistant.Deps{
		Claude: claude.New("", audit.New(memDB.DB)), // unavailable
		Memory: memory.New(memDB.DB),
		Audit:  audit.New(memDB.DB),
		Owner:  "Tester",
	}))

	srv, withSession := newTestServerWith(t, reg)

	// Dashboard card.
	req := httptest.NewRequest("GET", "/api/dashboard", nil)
	withSession(req)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("dashboard want 200, got %d", rec.Code)
	}
	var dash dashboardResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &dash); err != nil {
		t.Fatalf("decode dashboard: %v", err)
	}
	var found bool
	for _, m := range dash.Modules {
		if m.Name == "claude" {
			found = true
			card, _ := m.Card.(map[string]any)
			if avail, _ := card["available"].(bool); avail {
				t.Errorf("expected available=false with no API key, card=%v", card)
			}
		}
	}
	if !found {
		t.Fatal("claude card not present on dashboard")
	}

	// Morning briefing degrades gracefully.
	req = httptest.NewRequest("GET", "/api/claude/morning", nil)
	withSession(req)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("morning want 200, got %d", rec.Code)
	}
	var morning struct {
		Available bool   `json:"available"`
		Message   string `json:"message"`
		Degraded  bool   `json:"degraded"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &morning); err != nil {
		t.Fatalf("decode morning: %v", err)
	}
	if morning.Available {
		t.Error("expected available=false with no API key")
	}
	if morning.Message == "" {
		t.Error("expected a non-empty fallback message")
	}
}
