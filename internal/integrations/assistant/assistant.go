// Package assistant is the "Ask Nexus" module: it wires the Claude client and
// the memory store behind the /api/claude/* routes and a dashboard card. It is
// strictly on rails — it answers questions, generates a morning briefing, and
// PROPOSES email drafts and "remember this" notes, but it never sends mail,
// creates events, or writes a note without an explicit confirm from the owner.
package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"nexus/internal/audit"
	"nexus/internal/claude"
	"nexus/internal/integrations"
	"nexus/internal/memory"
)

// summaryTimeout bounds each live context source (calendar/email/net worth) in
// the morning briefing so one slow source can't hang the request.
const summaryTimeout = 4 * time.Second

// keepRecentNotes is how many recent notes the weekly summarizer leaves behind
// after folding the rest into the profile (continuity without unbounded growth).
const keepRecentNotes = 10

// Deps are the assistant module's dependencies. The context providers are
// optional: any may be nil (not configured) and any may return "" (nothing to
// say) — the morning briefing degrades gracefully.
type Deps struct {
	Claude *claude.Client
	Memory *memory.Store
	Audit  *audit.Logger
	Owner  string

	CalendarSummary func(ctx context.Context) (string, error)
	EmailSummary    func(ctx context.Context) (string, error)
	NetWorthSummary func(ctx context.Context) (string, error)
}

// Module implements integrations.Module and integrations.Scheduler.
type Module struct {
	claude *claude.Client
	mem    *memory.Store
	audit  *audit.Logger
	owner  string

	calendarSummary func(ctx context.Context) (string, error)
	emailSummary    func(ctx context.Context) (string, error)
	netWorthSummary func(ctx context.Context) (string, error)
}

// New builds the assistant module.
func New(d Deps) *Module {
	owner := d.Owner
	if owner == "" {
		owner = "the owner"
	}
	return &Module{
		claude:          d.Claude,
		mem:             d.Memory,
		audit:           d.Audit,
		owner:           owner,
		calendarSummary: d.CalendarSummary,
		emailSummary:    d.EmailSummary,
		netWorthSummary: d.NetWorthSummary,
	}
}

func (m *Module) Name() string { return "claude" }

func (m *Module) Routes(r chi.Router) {
	// All behind session + CSRF (mounted in the protected group). morning is a
	// GET (read-only generation); the rest are POSTs.
	r.Post("/ask", m.handleAsk)
	r.Get("/morning", m.handleMorning)
	r.Post("/draft", m.handleDraft)
	r.Post("/remember", m.handleRemember)
}

// askCardData is the specialized payload the AskCard renderer consumes. The API
// key never reaches the frontend — only whether Claude is available and which
// model answers by default.
type askCardData struct {
	Label        string `json:"label"`
	Title        string `json:"title"`
	Available    bool   `json:"available"`
	DefaultModel string `json:"defaultModel"`
}

func (m *Module) Data(_ context.Context) (any, error) {
	return askCardData{
		Label:        "ASK NEXUS",
		Title:        "Ask Nexus",
		Available:    m.claude.Available(),
		DefaultModel: claude.ModelDefault,
	}, nil
}

// Jobs registers the weekly summarizer via the Scheduler seam.
func (m *Module) Jobs() []integrations.ScheduledJob {
	return []integrations.ScheduledJob{{
		Name:     "memory-summarizer",
		Interval: 7 * 24 * time.Hour,
		Run:      m.Summarize,
	}}
}

// persona is the on-rails system preamble shared by ask and morning.
func (m *Module) persona() string {
	return "You are Nexus, the private assistant for " + m.owner + ". " +
		"You are strictly on rails: you read context and draft or propose, but you " +
		"NEVER send email, create calendar events, or take real-world actions on your " +
		"own — the owner confirms those in the UI. Be terse, direct, and concrete; no " +
		"filler. If and only if you learn a durable fact or preference about the owner " +
		"that is worth remembering for future sessions, end your reply with one line " +
		"starting 'REMEMBER:' followed by that fact. Never invent facts."
}

// systemPrompt builds the full system prompt: persona plus the budgeted memory
// block. It returns the prompt and the injected memory stats (for response
// metadata / debugging).
func (m *Module) systemPrompt(ctx context.Context) (string, memory.Assembled, error) {
	mem, err := m.mem.Assemble(ctx, memory.DefaultBudget)
	if err != nil {
		return "", memory.Assembled{}, err
	}
	sys := m.persona()
	if mem.Text != "" {
		sys += "\n\n" + mem.Text
	}
	return sys, mem, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
