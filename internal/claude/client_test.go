package claude

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"nexus/internal/audit"
	"nexus/internal/db"
)

func testAuditor(t *testing.T) (*audit.Logger, *db.DB) {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return audit.New(database.DB), database
}

func TestCompleteUnavailable(t *testing.T) {
	auditor, _ := testAuditor(t)
	c := New("", auditor) // no key
	if c.Available() {
		t.Fatal("expected unavailable with empty key")
	}
	if _, err := c.Complete(context.Background(), Request{Messages: []Message{{Role: "user", Content: "hi"}}}); err != ErrUnavailable {
		t.Fatalf("want ErrUnavailable, got %v", err)
	}
}

func TestCompleteParsesResponseAndAuditsTokensNotContent(t *testing.T) {
	auditor, database := testAuditor(t)

	const secret = "the user's private medical history"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Verify the request is well-formed and authenticated.
		if r.Header.Get("x-api-key") != "test-key" {
			t.Errorf("missing/wrong x-api-key header")
		}
		if r.Header.Get("anthropic-version") != apiVersion {
			t.Errorf("missing anthropic-version header")
		}
		var req apiRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Model == "" || req.MaxTokens == 0 {
			t.Errorf("model/max_tokens not set: %+v", req)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":       "claude-haiku-4-5",
			"stop_reason": "end_turn",
			"content":     []map[string]string{{"type": "text", "text": secret}},
			"usage":       map[string]int{"input_tokens": 42, "output_tokens": 7},
		})
	}))
	defer ts.Close()

	orig := apiURL
	apiURL = ts.URL
	defer func() { apiURL = orig }()

	c := New("test-key", auditor)
	res, err := c.Complete(context.Background(), Request{
		Messages:  []Message{{Role: "user", Content: "tell me"}},
		MaxTokens: 256,
	})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if res.Text != secret {
		t.Fatalf("text = %q", res.Text)
	}
	if res.InputTokens != 42 || res.OutputTokens != 7 {
		t.Fatalf("usage = in %d out %d", res.InputTokens, res.OutputTokens)
	}

	// The audit log must record the event + token counts but NEVER the content.
	var event, detail string
	err = database.QueryRow(`SELECT event, detail FROM audit_log WHERE event = ? ORDER BY id DESC LIMIT 1`,
		audit.EventClaudeCall).Scan(&event, &detail)
	if err != nil {
		t.Fatalf("no audit row: %v", err)
	}
	if strings.Contains(detail, secret) {
		t.Fatalf("audit detail leaked response content: %q", detail)
	}
	if !strings.Contains(detail, "in=42") || !strings.Contains(detail, "out=7") {
		t.Fatalf("audit detail missing token counts: %q", detail)
	}
}

func TestCompleteRefusalSurfaces(t *testing.T) {
	auditor, _ := testAuditor(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":       "claude-haiku-4-5",
			"stop_reason": "refusal",
			"content":     []map[string]string{},
			"usage":       map[string]int{"input_tokens": 5, "output_tokens": 0},
		})
	}))
	defer ts.Close()
	orig := apiURL
	apiURL = ts.URL
	defer func() { apiURL = orig }()

	c := New("test-key", auditor)
	_, err := c.Complete(context.Background(), Request{Messages: []Message{{Role: "user", Content: "x"}}})
	if err == nil {
		t.Fatal("expected an error on refusal stop_reason")
	}
}
