// Package advisor is the ADVISOR tab: a personal financial advisor chat run on
// the owner's Claude subscription through the Claude Code CLI (`claude -p`,
// never the API). The model sees the owner's data only through this module's
// MCP tools, served in-process on loopback so they share the net-worth price
// cache and the one SQLite writer. Long-term memory (facts, conversation
// summaries) lives in SQLite and is injected into each fresh CLI session.
package advisor

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"nexus/internal/audit"
	"nexus/internal/claudecli"
	"nexus/internal/integrations"
	"nexus/internal/integrations/networth"
	"nexus/internal/mcp"
)

//go:embed advisor_system_prompt.md
var defaultPrompt []byte

// Deps are the advisor's dependencies. Current and Quote come from the
// networth module, so the advisor never re-implements valuation or pricing.
type Deps struct {
	DB      *sql.DB
	Audit   *audit.Logger
	SelfURL string // loopback base URL the CLI reaches the MCP endpoint on
	Current func(ctx context.Context) (networth.Current, error)
	Quote   func(ctx context.Context, ticker string) (networth.Quote, string, error)
}

// Module implements integrations.Module and integrations.Scheduler.
type Module struct {
	store      *store
	deps       Deps
	token      string // per-boot secret in the MCP URL path
	bin        string // claude binary; "" when not on PATH
	sandbox    string // empty working dir for every CLI run
	promptPath string
	setupErr   string

	mu        sync.Mutex
	active    map[int64]*turn // conversation → running turn (or summary)
	billing   claudecli.Billing
	usage     *claudecli.RateLimit
	usageAt   time.Time
	opusUntil time.Time
}

// New builds the module, creating ~/.nexus/advisor-sandbox and writing the
// default system prompt to ~/.nexus/advisor/advisor_system_prompt.md on first
// run (edit that file; new conversations pick it up).
func New(d Deps) *Module {
	m := &Module{store: &store{db: d.DB}, deps: d, token: randHex(24), active: map[int64]*turn{}}
	m.bin, _ = claudecli.Bin()
	home, err := os.UserHomeDir()
	if err != nil {
		m.setupErr = "no home directory: " + err.Error()
		return m
	}
	m.sandbox = filepath.Join(home, ".nexus", "advisor-sandbox")
	m.promptPath = filepath.Join(home, ".nexus", "advisor", "advisor_system_prompt.md")
	for _, dir := range []string{m.sandbox, filepath.Dir(m.promptPath)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			m.setupErr = err.Error()
			return m
		}
	}
	if _, err := os.Stat(m.promptPath); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(m.promptPath, defaultPrompt, 0o600); err != nil {
			m.setupErr = err.Error()
		}
	}
	return m
}

func (m *Module) Name() string { return "advisor" }

func (m *Module) Routes(r chi.Router) {
	r.Get("/status", m.handleStatus)
	r.Post("/selftest", m.handleSelfTest)
	r.Post("/settings", m.handleSaveSettings)
	r.Post("/chat", m.handleChat)
	r.Get("/conversations", m.handleConversations)
	r.Get("/conversations/{id}", m.handleConversation)
	r.Delete("/conversations/{id}", m.handleDeleteConversation)
	r.Get("/facts", m.handleFacts)
	r.Post("/facts", m.handleAddFact)
	r.Post("/facts/{id}", m.handleEditFact)
	r.Delete("/facts/{id}", m.handleDeleteFact)
	r.Post("/facts/{id}/undo", m.handleUndoFact)
	r.Get("/plan", m.handlePlan)
	r.Post("/plan/accounts", m.handleSaveLabel)
	r.Post("/plan/income", m.handleSaveIncome)
	r.Post("/plan/goals", m.handleSaveGoal)
	r.Post("/plan/targets", m.handleSaveTarget)
	r.Delete("/plan/{table}/{id}", m.handleDeletePlanRow)
}

// MountPublic serves the advisor's MCP endpoint outside the session gate: the
// CLI has no cookie. It's gated by a per-boot secret path, loopback-only, and
// only answers for a conversation with a turn in flight.
func (m *Module) MountPublic(r chi.Router) {
	r.Handle("/advisor-mcp/{token}/{conv}", http.HandlerFunc(m.handleMCP))
}

func (m *Module) Data(_ context.Context) (any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return map[string]any{"available": m.available(), "billingOK": m.billing.OK}, nil
}

func (m *Module) Jobs() []integrations.ScheduledJob {
	return []integrations.ScheduledJob{{Name: "advisor-summaries", Interval: 10 * time.Minute, Run: m.summarizeIdle}}
}

func (m *Module) available() bool { return m.bin != "" && m.setupErr == "" }

func (m *Module) mcpURL(conv int64) string {
	return m.deps.SelfURL + "/api/advisor-mcp/" + m.token + "/" + itoa(conv)
}

// RunSelfTest checks, with one tiny prompt, that the CLI bills the subscription.
// main runs it in the background at boot; the tab shows a banner if it fails.
func (m *Module) RunSelfTest(ctx context.Context) claudecli.Billing {
	b := claudecli.Billing{Checked: true, Detail: "the `claude` CLI was not found on PATH"}
	var rl *claudecli.RateLimit
	switch {
	case m.setupErr != "":
		b.Detail = m.setupErr
	case m.bin != "":
		b, rl = claudecli.SelfTest(ctx, m.bin, m.sandbox)
	}
	m.setUsage(rl)
	m.mu.Lock()
	m.billing = b
	m.mu.Unlock()
	if b.OK {
		log.Printf("advisor: billing self-test ok (%s, CLI %s)", b.Detail, b.Version)
	} else {
		log.Printf("advisor: WARNING billing self-test failed: %s", b.Detail)
	}
	if m.deps.Audit != nil {
		m.deps.Audit.LogEvent(ctx, audit.EventClaudeCall, "advisor billing self-test: ok="+strconv.FormatBool(b.OK))
	}
	return b
}

// --- usage state -----------------------------------------------------------------

func (m *Module) setUsage(rl *claudecli.RateLimit) {
	if rl == nil {
		return
	}
	m.mu.Lock()
	m.usage, m.usageAt = rl, time.Now()
	m.mu.Unlock()
}

func (m *Module) usageView() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.usage == nil {
		return nil
	}
	return map[string]any{
		"status": m.usage.Status, "type": m.usage.RateLimitType, "resetsAt": m.usage.ResetsAt,
		"windows": m.usage.Windows, "updatedAt": m.usageAt.UTC().Format(time.RFC3339),
	}
}

func (m *Module) opusLimitedUntil() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.opusUntil
}

func (m *Module) setOpusLimitedUntil(t time.Time) {
	m.mu.Lock()
	m.opusUntil = t
	m.mu.Unlock()
}

// --- MCP endpoint ----------------------------------------------------------------

func (m *Module) handleMCP(w http.ResponseWriter, r *http.Request) {
	conv, _ := strconv.ParseInt(chi.URLParam(r, "conv"), 10, 64)
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(host)
	m.mu.Lock()
	live := m.active[conv] != nil
	m.mu.Unlock()
	// CF-Connecting-IP means the request came through the tunnel, not this box.
	if r.Header.Get("CF-Connecting-IP") != "" || ip == nil || !ip.IsLoopback() ||
		subtle.ConstantTimeCompare([]byte(chi.URLParam(r, "token")), []byte(m.token)) != 1 || !live {
		http.NotFound(w, r)
		return
	}
	mcp.ServeTools(w, r, "advisor", m.tools(conv))
}

// --- chat (SSE) --------------------------------------------------------------------

func (m *Module) handleChat(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ConversationID int64  `json:"conversationId"`
		Text           string `json:"text"`
		Checkin        bool   `json:"checkin"`
	}
	if !decode(w, r, &body) {
		return
	}
	text := strings.TrimSpace(body.Text)
	if body.Checkin {
		text = checkinPrompt
	}
	if text == "" || len(text) > 20000 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "message must be 1–20000 characters"})
		return
	}
	if !m.available() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "advisor unavailable: " + m.statusDetail()})
		return
	}
	// The turn finishes and is saved even if the tab closes mid-answer.
	ctx := context.WithoutCancel(r.Context())
	conv := body.ConversationID
	if conv == 0 {
		kind, title := "chat", titleFrom(text)
		if body.Checkin {
			kind, title = "checkin", "Weekly check-in · "+time.Now().Format("Jan 2")
		}
		id, err := m.store.createConversation(ctx, kind, title)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not create conversation"})
			return
		}
		conv = id
	} else if _, err := m.store.conversation(ctx, conv); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "conversation not found"})
		return
	}

	rc := http.NewResponseController(w)
	t := &turn{conv: conv, send: func(v any) {
		b, _ := json.Marshal(v)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		_ = rc.Flush()
	}}
	if !m.claim(conv, t) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "the advisor is still working on this conversation"})
		return
	}
	defer m.release(conv)

	_ = rc.SetWriteDeadline(time.Time{}) // an Opus turn with tools outlives the server's 60s write timeout
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	t.emit(map[string]any{"type": "meta", "conversationId": conv})
	if m.deps.Audit != nil {
		m.deps.Audit.LogEvent(ctx, audit.EventClaudeCall, "advisor turn (conversation "+itoa(conv)+")")
	}
	if err := m.runTurn(ctx, t, conv, text); err != nil {
		log.Printf("advisor: turn failed: %v", err)
		t.emit(map[string]any{"type": "error", "error": "the advisor hit an internal error"})
	}
}

func titleFrom(text string) string {
	line := strings.TrimSpace(strings.SplitN(text, "\n", 2)[0])
	if r := []rune(line); len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return line
}

func (m *Module) statusDetail() string {
	if m.setupErr != "" {
		return m.setupErr
	}
	if m.bin == "" {
		return "the `claude` CLI was not found on PATH"
	}
	return "ok"
}

// --- status & settings ---------------------------------------------------------------

func (m *Module) handleStatus(w http.ResponseWriter, r *http.Request) {
	st, err := m.store.settings(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not load settings"})
		return
	}
	m.mu.Lock()
	billing, until := m.billing, m.opusUntil
	m.mu.Unlock()
	var limitedUntil int64
	if until.After(time.Now()) {
		limitedUntil = until.Unix()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"available": m.available(), "detail": m.statusDetail(), "billing": billing, "usage": m.usageView(),
		"opusLimitedUntil": limitedUntil, "settings": st, "promptPath": m.promptPath,
		"model": claudecli.ModelOpus, "fallbackModel": claudecli.ModelSonnet,
	})
}

func (m *Module) handleSelfTest(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, m.RunSelfTest(r.Context()))
}

func (m *Module) handleSaveSettings(w http.ResponseWriter, r *http.Request) {
	var st Settings
	if !decode(w, r, &st) {
		return
	}
	if err := m.store.saveSettings(r.Context(), st); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not save settings"})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// --- conversations ---------------------------------------------------------------------

func (m *Module) handleConversations(w http.ResponseWriter, r *http.Request) {
	cs, err := m.store.conversations(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not list conversations"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversations": cs})
}

func (m *Module) handleConversation(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	c, err := m.store.conversation(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "conversation not found"})
		return
	}
	msgs, err := m.store.messages(r.Context(), id, 0)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not load messages"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversation": c, "messages": msgs})
}

func (m *Module) handleDeleteConversation(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	if err := m.store.deleteConversation(r.Context(), id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not delete conversation"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --- facts ---------------------------------------------------------------------------

func (m *Module) handleFacts(w http.ResponseWriter, r *http.Request) {
	fs, err := m.store.facts(r.Context(), r.URL.Query().Get("all") == "1")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not list facts"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"facts": fs, "categories": categories})
}

func (m *Module) handleAddFact(w http.ResponseWriter, r *http.Request) {
	var b struct{ Category, Content string }
	if !decode(w, r, &b) {
		return
	}
	f, err := m.store.addFact(r.Context(), b.Category, b.Content, 0)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, f)
}

func (m *Module) handleEditFact(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	var b struct{ Category, Content string }
	if !decode(w, r, &b) {
		return
	}
	if err := m.store.editFact(r.Context(), id, b.Category, b.Content); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (m *Module) handleDeleteFact(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	if err := m.store.deleteFact(r.Context(), id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not delete fact"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (m *Module) handleUndoFact(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	var b struct{ Op string }
	if !decode(w, r, &b) {
		return
	}
	if err := m.store.undo(r.Context(), b.Op, id); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --- planning inputs -------------------------------------------------------------------

func (m *Module) handlePlan(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	s, err := m.snapshot(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not build snapshot"})
		return
	}
	labels, err1 := m.store.labels(ctx)
	targets, err2 := m.store.targets(ctx)
	goals, err3 := m.store.goals(ctx)
	incomes, err4 := m.store.incomes(ctx)
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not load plan"})
		return
	}
	type acct struct {
		snapAccount
		Label label `json:"label"`
	}
	accts := make([]acct, 0, len(s.Accounts))
	for _, a := range s.Accounts {
		l := labels[a.Ref]
		l.Ref = a.Ref
		accts = append(accts, acct{a, l})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"accounts": accts, "income": incomes, "goals": goals, "goalStatus": s.Goals,
		"targets": targets, "drift": s.Drift, "incomeSummary": s.Income,
		"assetClasses": []string{"us_equity", "intl_equity", "global_equity", "bonds", "precious_metals", "crypto", "real_estate", "cash"},
	})
}

func (m *Module) handleSaveLabel(w http.ResponseWriter, r *http.Request) {
	var l label
	if !decode(w, r, &l) {
		return
	}
	if l.Ref == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "ref is required"})
		return
	}
	if err := m.store.saveLabel(r.Context(), l); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid account type or tax treatment"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (m *Module) handleSaveIncome(w http.ResponseWriter, r *http.Request) {
	var b struct {
		ID                                                   int64
		Source, Amount, Frequency, StartDate, EndDate, Notes string
	}
	if !decode(w, r, &b) {
		return
	}
	cents, err := networth.ParseCents(b.Amount)
	switch {
	case strings.TrimSpace(b.Source) == "":
		err = errors.New("source is required")
	case err != nil:
		err = errors.New("amount is not a valid number")
	case perMonth[b.Frequency] == nil && b.Frequency != "once":
		err = errors.New("frequency must be weekly, biweekly, semimonthly, monthly, yearly or once")
	case !validDate(b.StartDate) || !validDate(b.EndDate):
		err = errors.New("dates must be YYYY-MM-DD")
	}
	if err == nil {
		err = m.store.saveIncome(r.Context(), income{ID: b.ID, Source: strings.TrimSpace(b.Source), AmountCents: cents,
			Frequency: b.Frequency, StartDate: b.StartDate, EndDate: b.EndDate, Notes: strings.TrimSpace(b.Notes)})
	}
	respondSaved(w, err)
}

func (m *Module) handleSaveGoal(w http.ResponseWriter, r *http.Request) {
	var b struct {
		ID                                                   int64
		Name, Target, TargetDate, AccountRef, Current, Notes string
		Priority                                             int
	}
	if !decode(w, r, &b) {
		return
	}
	g := goal{ID: b.ID, Name: strings.TrimSpace(b.Name), TargetDate: b.TargetDate, AccountRef: b.AccountRef,
		Priority: b.Priority, Notes: strings.TrimSpace(b.Notes)}
	if g.Priority == 0 {
		g.Priority = 2
	}
	var err error
	g.TargetCents, err = networth.ParseCents(b.Target)
	switch {
	case g.Name == "":
		err = errors.New("name is required")
	case err != nil:
		err = errors.New("target is not a valid number")
	case !validDate(b.TargetDate):
		err = errors.New("target date must be YYYY-MM-DD")
	case g.Priority < 1 || g.Priority > 3:
		err = errors.New("priority must be 1, 2 or 3")
	}
	if err == nil && strings.TrimSpace(b.Current) != "" {
		c, cerr := networth.ParseCents(b.Current)
		if cerr != nil {
			err = errors.New("current amount is not a valid number")
		}
		g.CurrentCents = &c
	}
	if err == nil {
		err = m.store.saveGoal(r.Context(), g)
	}
	respondSaved(w, err)
}

func (m *Module) handleSaveTarget(w http.ResponseWriter, r *http.Request) {
	var b struct {
		ID                         int64
		AccountRef, Key, TargetPct string
	}
	if !decode(w, r, &b) {
		return
	}
	// ParseCents scales by 100, so "30.5" percent becomes 3050 basis points.
	bp, err := networth.ParseCents(b.TargetPct)
	key := strings.TrimSpace(b.Key)
	switch {
	case key == "":
		err = errors.New("ticker or asset class is required")
	case err != nil || bp < 0 || bp > 10000:
		err = errors.New("target % must be between 0 and 100")
	}
	if err == nil {
		if !strings.Contains(key, "_") && key != "cash" && key != "bonds" && key != "crypto" {
			key = strings.ToUpper(key) // tickers upper, asset classes as listed
		}
		err = m.store.saveTarget(r.Context(), target{ID: b.ID, AccountRef: b.AccountRef, Key: key, TargetBP: bp})
	}
	respondSaved(w, err)
}

func (m *Module) handleDeletePlanRow(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	table := map[string]string{"income": "income", "goals": "goals", "targets": "target_allocations"}[chi.URLParam(r, "table")]
	if table == "" {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
		return
	}
	respondSaved(w, m.store.deleteRow(r.Context(), table, id))
}

// --- helpers -------------------------------------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return false
	}
	return true
}

func respondSaved(w http.ResponseWriter, err error) {
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func idParam(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid id"})
		return 0, false
	}
	return id, true
}

func validDate(s string) bool {
	if s == "" {
		return true
	}
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
