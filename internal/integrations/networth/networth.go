// Package networth is the Net Worth module (Phase 5): holdings valued at live
// prices, manual cash/liability balances, monthly snapshots, a 30-day delta, and
// a staleness nudge. Money is integer cents end-to-end (see money.go) so there
// is no float rounding in storage or the running total. The module degrades
// gracefully: a price-provider outage falls back to the last-known price (or
// "–"), and it never crashes the dashboard.
package networth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"nexus/internal/audit"
	"nexus/internal/crypto"
	"nexus/internal/integrations"
)

const staleAfterDays = 7

// Deps are the Net Worth module's dependencies.
type Deps struct {
	DB            *sql.DB
	Audit         *audit.Logger
	Cipher        *crypto.Cipher
	FinnhubKey    string
	TwelveDataKey string
	Plaid         PlaidDeps
}

// Module implements integrations.Module and integrations.Scheduler.
type Module struct {
	store  *store
	pricer *pricer
	charts *chartFetcher
	hist   *histFetcher
	mail   *bankMail
	plaid  *plaidClient
	audit  *audit.Logger

	// cached Plaid data for history reconstruction, refreshed on histTTL: the
	// earliest investment buy date per ticker (to zero a holding before it was
	// owned) and the cash/liability transactions (to move bank balances over
	// time instead of holding them flat).
	buyMu    sync.Mutex
	buyDates map[string]time.Time
	buyAt    time.Time
	txns     []plaidTxn
	txnsAt   time.Time
}

// New builds the Net Worth module.
func New(d Deps) *Module {
	httpc := &http.Client{} // per-request deadlines come from the context
	return &Module{
		store:  &store{db: d.DB},
		pricer: newPricer(d.FinnhubKey, d.TwelveDataKey, d.Audit, httpc),
		charts: newChartFetcher(d.FinnhubKey, httpc),
		hist:   newHistFetcher(httpc),
		mail:   newBankMail(d.DB, d.Cipher, d.Audit),
		plaid:  newPlaid(d.DB, d.Cipher, d.Audit, httpc, d.Plaid),
		audit:  d.Audit,
	}
}

func (m *Module) Name() string { return "networth" }

func (m *Module) Routes(r chi.Router) {
	r.Get("/summary", m.handleSummary)
	r.Get("/holdings", m.handleListHoldings)
	r.Post("/holdings", m.handleUpsertHolding)
	r.Delete("/holdings/{id}", m.handleDeleteHolding)
	r.Get("/balances", m.handleListBalances)
	r.Post("/balances", m.handleUpsertBalance)
	r.Delete("/balances/{id}", m.handleDeleteBalance)
	r.Post("/snapshot", m.handleSnapshot)
	r.Get("/chart/{ticker}", m.handleChart)
	r.Get("/history", m.handleHistory)
	r.Route("/email-import", func(sr chi.Router) {
		sr.Get("/settings", m.handleBankMailSettings)
		sr.Post("/settings", m.handleSaveBankMailSettings)
		sr.Post("/sync", m.handleRunBankMailSync)
	})
	r.Route("/plaid", func(sr chi.Router) {
		sr.Get("/", m.handlePlaidStatus)
		sr.Post("/link-token", m.handlePlaidLinkToken)
		sr.Post("/exchange", m.handlePlaidExchange)
		sr.Post("/sync", m.handlePlaidSync)
		sr.Post("/backfill", m.handlePlaidBackfill)
		sr.Delete("/items/{id}", m.handlePlaidRemove)
	})
}

// Jobs registers the monthly snapshot via the Scheduler seam.
func (m *Module) Jobs() []integrations.ScheduledJob {
	return []integrations.ScheduledJob{
		{
			Name:     "networth-snapshot",
			Interval: 30 * 24 * time.Hour,
			Run:      m.monthlySnapshot,
		},
		{
			Name:     "bank-mail-sync",
			Interval: 2 * time.Minute,
			Run:      m.bankMailSync,
		},
		{
			Name:     "plaid-sync",
			Interval: 24 * time.Hour,
			Run:      m.plaidSync,
		},
	}
}

func (m *Module) plaidSync(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if err := m.plaid.sync(ctx); err != nil {
		return err
	}
	m.refreshHistory(ctx)
	return nil
}

// refreshHistory rebuilds the net-worth history from Plaid transactions after a
// balance sync. If the backfill can't run (e.g. a freshly-linked item whose
// transactions aren't ready yet), it falls back to a plain daily snapshot so the
// graph still advances.
func (m *Module) refreshHistory(ctx context.Context) {
	if _, err := m.backfillHistory(ctx); err != nil {
		m.snapshotDaily(ctx)
	}
}

// snapshotDaily records one net-worth snapshot per day (best-effort) so the
// history graph keeps extending forward even when a backfill isn't available.
func (m *Module) snapshotDaily(ctx context.Context) {
	if has, err := m.store.snapshotInLastDay(ctx); err == nil && !has {
		_ = m.takeSnapshot(ctx)
	}
}

// backfillHistory reconstructs a weekly net-worth history from Plaid transaction
// data and reseeds the snapshot series. Every transaction changes net worth by
// exactly −amount (transfers between linked accounts cancel), so the net worth
// at a past date D is: currentNetWorth + Σ(amounts of cash/credit transactions
// dated after D). Investment accounts are held flat at their current value
// (market moves aren't in the transaction feed). Returns the number of points.
func (m *Module) backfillHistory(ctx context.Context) (int, error) {
	st, err := m.plaid.status(ctx)
	if err != nil {
		return 0, err
	}
	if !st.Connected {
		return 0, errors.New("link a bank first")
	}
	acctKind := make(map[string]string, len(st.Accounts))
	for _, a := range st.Accounts {
		acctKind[a.ID] = a.Kind
	}

	txns, err := m.plaid.fetchTransactions(ctx, acctKind)
	if err != nil {
		return 0, err
	}

	cur, err := m.gather(ctx)
	if err != nil {
		return 0, err
	}
	totals := cur.totals

	// Oldest transaction date bounds how far back we can reconstruct.
	today := time.Now().UTC().Truncate(24 * time.Hour)
	oldest := today
	for _, t := range txns {
		if d, err := time.Parse("2006-01-02", t.Date); err == nil && d.Before(oldest) {
			oldest = d
		}
	}

	if err := m.store.deleteAllSnapshots(ctx); err != nil {
		return 0, err
	}

	points := 0
	for d := today; !d.Before(oldest); d = d.AddDate(0, 0, -7) {
		var sumDep, sumCred float64
		for _, t := range txns {
			td, perr := time.Parse("2006-01-02", t.Date)
			if perr != nil || !td.After(d) {
				continue
			}
			if t.Kind == "liability" {
				sumCred += t.Amount
			} else {
				sumDep += t.Amount
			}
		}
		liquid := totals.LiquidCents + int64(math.Round(sumDep*100))
		liab := totals.LiabilitiesCents - int64(math.Round(sumCred*100))
		invested := totals.InvestedCents
		at := Totals{
			LiquidCents:      liquid,
			LiabilitiesCents: liab,
			InvestedCents:    invested,
			TotalCents:       invested + liquid - liab,
		}
		captured := d.Format("2006-01-02") + "T12:00:00Z"
		if err := m.store.insertSnapshotAt(ctx, captured, at); err != nil {
			return 0, err
		}
		points++
	}

	m.audit.LogEvent(ctx, audit.EventStateChange,
		fmt.Sprintf("networth history backfilled (%d weekly points)", points))
	return points, nil
}

func (m *Module) handlePlaidBackfill(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()
	n, err := m.backfillHistory(ctx)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "points": n})
}

// state is the fully-computed net-worth picture used by both the dashboard card
// and the summary endpoint.
type state struct {
	totals    Totals
	holdings  []HoldingValue
	balances  []Balance
	plaid     plaidStatus
	baseCents int64
	hasDelta  bool
	spark     []int64
	staleDays float64
	stale     bool
	lastAt    string
}

// gather computes the current net-worth state: live-valued holdings, balances,
// totals, the 30-day delta base, the sparkline series, and staleness.
func (m *Module) gather(ctx context.Context) (state, error) {
	holdings, err := m.store.listHoldings(ctx)
	if err != nil {
		return state{}, err
	}
	balances, err := m.store.listBalances(ctx)
	if err != nil {
		return state{}, err
	}

	pl, err := m.plaid.status(ctx)
	if err != nil {
		return state{}, err
	}

	// Plaid is the source of truth for cash + debt. When a bank is linked, the
	// manual cash/liability balances (and the old bankmail-tracked figures) are
	// excluded from the total so they don't double-count — Plaid overrides them.
	// Holdings (investments) always stand; balance sync doesn't value those.
	balForTotal := balances
	if len(pl.Accounts) > 0 {
		balForTotal = nil
	}
	eq, cr := splitTickers(holdings)
	quotes := m.pricer.prices(ctx, eq, cr)
	totals, hv := compute(holdings, quotes, balForTotal)

	// Fold in Plaid-synced accounts by bucket: depository → liquid, credit/loan →
	// liabilities, investment/brokerage → invested.
	for _, a := range pl.Accounts {
		switch a.Kind {
		case "liability":
			totals.LiabilitiesCents += a.BalanceCents
		case "invested":
			totals.InvestedCents += a.BalanceCents
		default:
			totals.LiquidCents += a.BalanceCents
		}
	}
	totals.TotalCents = totals.InvestedCents + totals.LiquidCents - totals.LiabilitiesCents

	base, ok, err := m.store.snapshotForDelta(ctx)
	if err != nil {
		return state{}, err
	}
	spark, err := m.store.sparkCents(ctx)
	if err != nil {
		return state{}, err
	}
	days, hasBal, err := m.store.staleness(ctx)
	if err != nil {
		return state{}, err
	}
	lastAt, err := m.store.lastSnapshotAt(ctx)
	if err != nil {
		return state{}, err
	}

	return state{
		totals:    totals,
		holdings:  hv,
		balances:  balances,
		plaid:     pl,
		baseCents: base,
		hasDelta:  ok,
		spark:     spark,
		staleDays: days,
		stale:     hasBal && days > staleAfterDays,
		lastAt:    lastAt,
	}, nil
}

// takeSnapshot computes the current totals and inserts a snapshot row.
func (m *Module) takeSnapshot(ctx context.Context) error {
	st, err := m.gather(ctx)
	if err != nil {
		return err
	}
	if err := m.store.insertSnapshot(ctx, st.totals); err != nil {
		return err
	}
	m.audit.LogEvent(ctx, audit.EventStateChange,
		fmt.Sprintf("networth snapshot taken (total=%s)", formatMoney(st.totals.TotalCents)))
	return nil
}

// monthlySnapshot is the scheduler job: it snapshots once a month, skipping if a
// snapshot already exists in the last 28 days (so restarts don't double-insert).
func (m *Module) monthlySnapshot(ctx context.Context) error {
	recent, err := m.store.recentSnapshot(ctx)
	if err != nil {
		return err
	}
	if recent {
		return nil
	}
	return m.takeSnapshot(ctx)
}

func (m *Module) bankMailSync(ctx context.Context) error {
	return m.mail.sync(ctx)
}

// NetWorthSummary is a one-line summary for the assistant's morning briefing.
// It returns "" (nothing to say) when no net worth is tracked yet.
func (m *Module) NetWorthSummary(ctx context.Context) (string, error) {
	st, err := m.gather(ctx)
	if err != nil {
		return "", err
	}
	if st.totals.TotalCents == 0 && len(st.holdings) == 0 {
		return "", nil
	}
	s := "net worth " + formatMoney(st.totals.TotalCents)
	if st.hasDelta {
		d, _ := formatDelta(st.totals.TotalCents-st.baseCents, st.baseCents)
		s += " (" + d + " /30d)"
	}
	return s, nil
}

// --- dashboard card ---

type cardData struct {
	Label         string  `json:"label"`
	Title         string  `json:"title"`
	Total         string  `json:"total"`
	TotalCents    int64   `json:"totalCents"`
	DeltaText     string  `json:"deltaText"`
	DeltaPositive bool    `json:"deltaPositive"`
	HasDelta      bool    `json:"hasDelta"`
	Spark         []int64 `json:"spark"`
	Stale         bool    `json:"stale"`
	StaleDays     int     `json:"staleDays"`
	EquityLive    bool    `json:"equityLive"`
}

func (m *Module) Data(ctx context.Context) (any, error) {
	st, err := m.gather(ctx)
	if err != nil {
		return nil, err
	}
	return m.card(st), nil
}

// MCPData is the full breakdown for the MCP query tool (internal/mcp Detailer):
// the four totals plus every named linked account, holding, and manual balance —
// so an agent can answer specific questions like an individual account's balance
// (e.g. "how much is in my Roth?"). Same numbers as the dashboard, just itemized.
func (m *Module) MCPData(ctx context.Context) (any, error) {
	st, err := m.gather(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"total":          formatMoney(st.totals.TotalCents),
		"liquid":         formatMoney(st.totals.LiquidCents),
		"invested":       formatMoney(st.totals.InvestedCents),
		"liabilities":    formatMoney(st.totals.LiabilitiesCents),
		"linkedAccounts": st.plaid.Accounts, // named bank/brokerage accounts (e.g. Roth IRA)
		"holdings":       st.holdings,       // per-position live values
		"manualBalances": st.balances,       // manually-tracked cash/liabilities
	}, nil
}

func (m *Module) card(st state) cardData {
	c := cardData{
		Label:      "NET WORTH",
		Title:      "Net Worth",
		Total:      formatMoney(st.totals.TotalCents),
		TotalCents: st.totals.TotalCents,
		Spark:      st.spark,
		Stale:      st.stale,
		StaleDays:  int(st.staleDays),
		EquityLive: m.pricer.equityConfigured(),
	}
	if st.hasDelta {
		c.DeltaText, c.DeltaPositive = formatDelta(st.totals.TotalCents-st.baseCents, st.baseCents)
		c.HasDelta = true
	} else {
		c.DeltaText = "—"
	}
	return c
}

// formatDelta renders a signed money delta with a percentage of the base
// magnitude, e.g. "+$1,234.56 (+1.2%)". The bool is true when the delta is ≥ 0.
func formatDelta(delta, base int64) (string, bool) {
	pos := delta >= 0
	mag := delta
	if mag < 0 {
		mag = -mag
	}
	sign := "+"
	if !pos {
		sign = "-"
	}
	out := sign + formatMoney(mag)
	if base != 0 {
		b := base
		if b < 0 {
			b = -b
		}
		out += fmt.Sprintf(" (%+.1f%%)", float64(delta)/float64(b)*100)
	}
	return out, pos
}
