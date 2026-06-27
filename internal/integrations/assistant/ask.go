package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"nexus/internal/audit"
	"nexus/internal/claude"
)

const askTimeout = 35 * time.Second

// askResponse is returned by /api/claude/ask. It carries the answer plus the
// routing decision (which model and why) as visible metadata, and an optional
// proposed memory note the owner can choose to save.
type askResponse struct {
	Available    bool   `json:"available"`
	Answer       string `json:"answer,omitempty"`
	Model        string `json:"model,omitempty"`
	Routing      string `json:"routing,omitempty"`
	InputTokens  int    `json:"inputTokens,omitempty"`
	OutputTokens int    `json:"outputTokens,omitempty"`
	MemoryTokens int    `json:"memoryTokens,omitempty"`
	Proposal     string `json:"proposal,omitempty"` // suggested note; saved only on confirm
	Error        string `json:"error,omitempty"`
}

func (m *Module) handleAsk(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Question string `json:"question"`
		Hard     bool   `json:"hard"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, askResponse{Error: "invalid request body"})
		return
	}
	question := strings.TrimSpace(body.Question)
	if question == "" {
		writeJSON(w, http.StatusBadRequest, askResponse{Error: "question is required"})
		return
	}
	if !m.claude.Available() {
		writeJSON(w, http.StatusOK, askResponse{Available: false, Error: "Claude unavailable — set ANTHROPIC_API_KEY"})
		return
	}

	model, reason := claude.Route(question, body.Hard)

	ctx, cancel := context.WithTimeout(r.Context(), askTimeout)
	defer cancel()

	sys, mem, err := m.systemPrompt(ctx)
	if err != nil {
		writeJSON(w, http.StatusOK, askResponse{Available: true, Error: "could not assemble memory"})
		return
	}

	res, err := m.claude.Complete(ctx, claude.Request{
		System:    sys,
		Messages:  []claude.Message{{Role: "user", Content: question}},
		Model:     model,
		MaxTokens: 1024,
	})
	if err != nil {
		// Surface a clear error state rather than blanking the card.
		writeJSON(w, http.StatusOK, askResponse{Available: true, Model: model, Routing: reason, Error: "Claude call failed"})
		return
	}

	answer, proposal := splitProposal(res.Text)
	writeJSON(w, http.StatusOK, askResponse{
		Available:    true,
		Answer:       answer,
		Model:        res.Model,
		Routing:      reason,
		InputTokens:  res.InputTokens,
		OutputTokens: res.OutputTokens,
		MemoryTokens: mem.Tokens,
		Proposal:     proposal,
	})
}

// splitProposal separates a trailing "REMEMBER: <fact>" line (the model's
// proposed memory note) from the answer. The note is only ever WRITTEN after an
// explicit confirm via /api/claude/remember — never here.
func splitProposal(text string) (answer, proposal string) {
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" {
			continue
		}
		if rest, ok := cutPrefixFold(trimmed, "REMEMBER:"); ok {
			proposal = strings.TrimSpace(rest)
			answer = strings.TrimSpace(strings.Join(lines[:i], "\n"))
			return answer, proposal
		}
		break // the REMEMBER line must be last (after trailing blanks)
	}
	return strings.TrimSpace(text), ""
}

// cutPrefixFold is a case-insensitive strings.CutPrefix.
func cutPrefixFold(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
		return s[len(prefix):], true
	}
	return s, false
}

// handleRemember writes a confirmed note. This is the ONLY path that persists a
// memory note, and it requires an explicit owner action (session + CSRF) — the
// model never writes notes itself.
func (m *Module) handleRemember(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Content string `json:"content"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	content := strings.TrimSpace(body.Content)
	if content == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "content is required"})
		return
	}
	if _, err := m.mem.AddNote(r.Context(), content, "note", false); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not save note"})
		return
	}
	m.audit.LogEvent(r.Context(), audit.EventStateChange, "memory note added (confirmed)")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
