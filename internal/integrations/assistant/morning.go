package assistant

import (
	"context"
	"net/http"
	"strings"
	"time"

	"nexus/internal/claude"
)

const morningTimeout = 30 * time.Second

type morningResponse struct {
	Available bool   `json:"available"`
	Message   string `json:"message"`
	Model     string `json:"model,omitempty"`
	Degraded  bool   `json:"degraded,omitempty"` // a fallback string, not a generated one
}

// handleMorning generates a short good-morning briefing from the compact profile
// plus today's calendar, the unread-email glance, and the net-worth delta. Any
// source may be missing (not configured) or fail — the briefing degrades to
// whatever context is available, and a Claude failure or missing key falls back
// to a plain greeting rather than blanking the hero.
func (m *Module) handleMorning(w http.ResponseWriter, r *http.Request) {
	if !m.claude.Available() {
		writeJSON(w, http.StatusOK, morningResponse{Available: false, Message: fallbackGreeting(), Degraded: true})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), morningTimeout)
	defer cancel()

	contextText := m.gatherContext(ctx)

	sys, _, err := m.systemPrompt(ctx)
	if err != nil {
		writeJSON(w, http.StatusOK, morningResponse{Available: true, Message: fallbackGreeting(), Degraded: true})
		return
	}

	prompt := "Today is " + time.Now().Format("Monday, January 2, 2006") + ". " +
		"Write a single punchy morning status line for " + m.owner +
		" — ONE sentence, 15 words maximum. Lead with the single most important thing today. " +
		"Only describe an event as happening today if it is dated \"Today\" in the context below; " +
		"for anything dated a future day, name that day (e.g. \"Sat\") and never imply it is happening now. " +
		"No salutation header, no sign-off, no second sentence. It reads as a terminal status line, not an essay."
	if contextText != "" {
		prompt += "\n\nContext (dates are explicit — respect them):\n" + contextText
	} else {
		prompt += "\n\n(No live calendar/email/finance context is available right now — keep it brief and general.)"
	}

	res, err := m.claude.Complete(ctx, claude.Request{
		System:    sys,
		Messages:  []claude.Message{{Role: "user", Content: prompt}},
		Model:     claude.ModelDefault, // a briefing is a simple task
		MaxTokens: 80,                  // one short sentence — keep it tight
	})
	if err != nil || strings.TrimSpace(res.Text) == "" {
		writeJSON(w, http.StatusOK, morningResponse{Available: true, Message: fallbackGreeting(), Degraded: true})
		return
	}

	// The morning prompt doesn't ask for a REMEMBER line, but strip one if it
	// leaks in so it never shows in the hero.
	msg, _ := splitProposal(res.Text)
	writeJSON(w, http.StatusOK, morningResponse{Available: true, Message: msg, Model: res.Model})
}

// gatherContext collects compact summaries from each configured source, each
// under its own timeout. Individual failures are skipped so one bad source
// can't blank the briefing.
func (m *Module) gatherContext(ctx context.Context) string {
	var lines []string
	add := func(label string, fn func(ctx context.Context) (string, error)) {
		if fn == nil {
			return
		}
		sctx, cancel := context.WithTimeout(ctx, summaryTimeout)
		defer cancel()
		s, err := fn(sctx)
		if err != nil || strings.TrimSpace(s) == "" {
			return
		}
		lines = append(lines, label+": "+strings.TrimSpace(s))
	}
	add("Calendar", m.calendarSummary)
	add("Email", m.emailSummary)
	add("Net worth", m.netWorthSummary)
	return strings.Join(lines, "\n")
}

// fallbackGreeting is shown when Claude is unavailable or the call fails.
func fallbackGreeting() string {
	switch h := time.Now().Hour(); {
	case h < 5:
		return "Still up. Nexus is online."
	case h < 12:
		return "Good morning. Nexus is online."
	case h < 18:
		return "Good afternoon. Nexus is online."
	default:
		return "Good evening. Nexus is online."
	}
}
