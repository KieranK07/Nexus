package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"nexus/internal/claude"
)

const draftTimeout = 35 * time.Second

type draftResponse struct {
	Available bool   `json:"available"`
	To        string `json:"to,omitempty"`
	Subject   string `json:"subject,omitempty"`
	Body      string `json:"body,omitempty"`
	Model     string `json:"model,omitempty"`
	Error     string `json:"error,omitempty"`
}

// handleDraft has Claude PROPOSE an email draft from an instruction. It only
// returns the proposed subject/body — it never writes to Gmail. The owner
// reviews it and confirms, at which point the frontend saves it via the Phase 3
// gmail.compose path (/api/gmail/drafts), which itself only ever creates a
// draft and never sends. This keeps the whole flow on rails.
func (m *Module) handleDraft(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Instruction string `json:"instruction"`
		To          string `json:"to"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, draftResponse{Error: "invalid request body"})
		return
	}
	instruction := strings.TrimSpace(body.Instruction)
	if instruction == "" {
		writeJSON(w, http.StatusBadRequest, draftResponse{Error: "instruction is required"})
		return
	}
	if !m.claude.Available() {
		writeJSON(w, http.StatusOK, draftResponse{Available: false, Error: "Claude unavailable — set ANTHROPIC_API_KEY"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), draftTimeout)
	defer cancel()

	sys := m.persona() + "\n\nYou are drafting an email for the owner to review and send themselves. " +
		"Return ONLY the email in this exact shape: the first line is 'Subject: <subject>', " +
		"then a blank line, then the body. Do not add commentary, and do not include a 'REMEMBER:' line."

	model, _ := claude.Route(instruction, false)
	res, err := m.claude.Complete(ctx, claude.Request{
		System:    sys,
		Messages:  []claude.Message{{Role: "user", Content: instruction}},
		Model:     model,
		MaxTokens: 800,
	})
	if err != nil {
		writeJSON(w, http.StatusOK, draftResponse{Available: true, Error: "Claude call failed"})
		return
	}

	subject, bodyText := splitEmail(res.Text)
	writeJSON(w, http.StatusOK, draftResponse{
		Available: true,
		To:        strings.TrimSpace(body.To),
		Subject:   subject,
		Body:      bodyText,
		Model:     res.Model,
	})
}

// splitEmail parses the "Subject: ...\n\n<body>" shape, tolerating a missing
// subject line.
func splitEmail(text string) (subject, body string) {
	text = strings.TrimSpace(text)
	lines := strings.SplitN(text, "\n", 2)
	if len(lines) > 0 {
		if rest, ok := cutPrefixFold(strings.TrimSpace(lines[0]), "Subject:"); ok {
			subject = strings.TrimSpace(rest)
			if len(lines) == 2 {
				body = strings.TrimSpace(lines[1])
			}
			return subject, body
		}
	}
	return "", text
}
