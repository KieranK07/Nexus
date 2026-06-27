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
	"fmt"
	"net/http"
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
}

// Module implements integrations.Module and integrations.Scheduler.
type Module struct {
	store  *store
	pricer *pricer
	charts *chartFetcher
	mail   *bankMail
	audit  *audit.Logger
}

// New builds the Net Worth module.
func New(d Deps) *Module {
	httpc := &http.Client{} // per-request deadlines come from the context
	return &Module{
		store:  &store{db: d.DB},
		pricer: newPricer(d.FinnhubKey, d.TwelveDataKey, d.Audit, httpc),
		charts: newChartFetcher(d.FinnhubKey, httpc),
		mail:   newBankMail(d.DB, d.Cipher, d.Audit),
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
	r.Route("/email-import", func(sr chi.Router) {
		sr.Get("/settings", m.handleBankMailSettings)
		sr.Post("/settings", m.handleSaveBankMailSettings)
		sr.Post("/sync", m.handleRunBankMailSync)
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
	}
}

// state is the fully-computed net-worth picture used by both the dashboard card
// and the summary endpoint.
type state struct {
	totals    Totals
	holdings  []HoldingValue
	balances  []Balance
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

	eq, cr := splitTickers(holdings)
	quotes := m.pricer.prices(ctx, eq, cr)
	totals, hv := compute(holdings, quotes, balances)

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
