package networth

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"nexus/internal/audit"
)

const (
	reqTimeout = 8 * time.Second
	maxBody    = 16 * 1024
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// summaryResponse is the full Net Worth payload for the dedicated tab.
type summaryResponse struct {
	Total            string         `json:"total"`
	TotalCents       int64          `json:"totalCents"`
	Liquid           string         `json:"liquid"`
	LiquidCents      int64          `json:"liquidCents"`
	Invested         string         `json:"invested"`
	InvestedCents    int64          `json:"investedCents"`
	Liabilities      string         `json:"liabilities"`
	LiabilitiesCents int64          `json:"liabilitiesCents"`
	Delta30d         string         `json:"delta30d"`
	Delta30dCents    int64          `json:"delta30dCents"`
	DeltaPositive    bool           `json:"deltaPositive"`
	HasDelta         bool           `json:"hasDelta"`
	Spark            []int64        `json:"spark"`
	Stale            bool           `json:"stale"`
	StaleDays        int            `json:"staleDays"`
	LastUpdated      string         `json:"lastUpdated"`
	EquityLive       bool           `json:"equityLive"`
	Holdings         []HoldingValue `json:"holdings"`
	Balances         []Balance      `json:"balances"`
	Plaid            plaidStatus    `json:"plaid"`
}

func (m *Module) handleSummary(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), reqTimeout)
	defer cancel()
	st, err := m.gather(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not compute net worth"})
		return
	}

	resp := summaryResponse{
		Total:            formatMoney(st.totals.TotalCents),
		TotalCents:       st.totals.TotalCents,
		Liquid:           formatMoney(st.totals.LiquidCents),
		LiquidCents:      st.totals.LiquidCents,
		Invested:         formatMoney(st.totals.InvestedCents),
		InvestedCents:    st.totals.InvestedCents,
		Liabilities:      formatMoney(st.totals.LiabilitiesCents),
		LiabilitiesCents: st.totals.LiabilitiesCents,
		Spark:            st.spark,
		Stale:            st.stale,
		StaleDays:        int(st.staleDays),
		LastUpdated:      st.lastAt,
		EquityLive:       m.pricer.equityConfigured(),
		Holdings:         st.holdings,
		Balances:         st.balances,
		Plaid:            st.plaid,
	}
	if st.hasDelta {
		resp.Delta30dCents = st.totals.TotalCents - st.baseCents
		resp.Delta30d, resp.DeltaPositive = formatDelta(resp.Delta30dCents, st.baseCents)
		resp.HasDelta = true
	} else {
		resp.Delta30d = "—"
	}
	if resp.Holdings == nil {
		resp.Holdings = []HoldingValue{}
	}
	if resp.Balances == nil {
		resp.Balances = []Balance{}
	}
	if resp.Spark == nil {
		resp.Spark = []int64{}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (m *Module) handleListHoldings(w http.ResponseWriter, r *http.Request) {
	hs, err := m.store.listHoldings(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not list holdings"})
		return
	}
	if hs == nil {
		hs = []Holding{}
	}
	writeJSON(w, http.StatusOK, hs)
}

func (m *Module) handleUpsertHolding(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID     int64  `json:"id"`
		Ticker string `json:"ticker"`
		Qty    string `json:"qty"`
		Type   string `json:"type"`
		Label  string `json:"label"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	ticker := strings.TrimSpace(body.Ticker)
	if ticker == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "ticker is required"})
		return
	}
	if body.Type != "equity" && body.Type != "crypto" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "type must be equity or crypto"})
		return
	}
	qty, err := parseQty(body.Qty)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "qty is not a valid number"})
		return
	}
	// Normalize tickers to match the providers' keyspaces (equity uppercase;
	// crypto resolved to a CoinGecko id, so "BTC" → "bitcoin") and store the
	// quantity canonically.
	if body.Type == "crypto" {
		ticker = resolveCryptoID(ticker)
	} else {
		ticker = strings.ToUpper(ticker)
	}
	h := Holding{
		ID:     body.ID,
		Ticker: ticker,
		Qty:    formatQty(qty),
		Type:   body.Type,
		Label:  strings.TrimSpace(body.Label),
	}
	if err := m.store.upsertHolding(r.Context(), h); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not save holding"})
		return
	}
	m.audit.LogEvent(r.Context(), audit.EventStateChange, "networth holding upserted ("+h.Type+")")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (m *Module) handleDeleteHolding(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	if err := m.store.deleteHolding(r.Context(), id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not delete holding"})
		return
	}
	m.audit.LogEvent(r.Context(), audit.EventStateChange, "networth holding deleted")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (m *Module) handleListBalances(w http.ResponseWriter, r *http.Request) {
	bs, err := m.store.listBalances(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not list balances"})
		return
	}
	if bs == nil {
		bs = []Balance{}
	}
	writeJSON(w, http.StatusOK, bs)
}

func (m *Module) handleUpsertBalance(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID     int64  `json:"id"`
		Label  string `json:"label"`
		Amount string `json:"amount"`
		Kind   string `json:"kind"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	label := strings.TrimSpace(body.Label)
	if label == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "label is required"})
		return
	}
	if body.Kind != "cash" && body.Kind != "liability" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "kind must be cash or liability"})
		return
	}
	cents, err := parseCents(body.Amount)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "amount is not a valid number"})
		return
	}
	b := Balance{ID: body.ID, Label: label, AmountCents: cents, Kind: body.Kind}
	if err := m.store.upsertBalance(r.Context(), b); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not save balance"})
		return
	}
	m.audit.LogEvent(r.Context(), audit.EventStateChange, "networth balance upserted ("+b.Kind+")")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (m *Module) handleDeleteBalance(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	if err := m.store.deleteBalance(r.Context(), id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not delete balance"})
		return
	}
	m.audit.LogEvent(r.Context(), audit.EventStateChange, "networth balance deleted")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (m *Module) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), reqTimeout)
	defer cancel()
	if err := m.takeSnapshot(ctx); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not take snapshot"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (m *Module) handleChart(w http.ResponseWriter, r *http.Request) {
	ticker := chi.URLParam(r, "ticker")
	typ := r.URL.Query().Get("type")
	if ticker == "" || (typ != "equity" && typ != "crypto") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "ticker and type=equity|crypto required"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	// A range other than 1d returns the daily-close series (Stooq/CoinGecko), so
	// the card trend lines work regardless of market hours or an equity key.
	if rng := r.URL.Query().Get("range"); rng != "" && rng != "1d" {
		pts := m.hist.rangePoints(ctx, ticker, typ, parseRange(rng))
		writeJSON(w, http.StatusOK, ChartResponse{Points: pts, NoData: len(pts) == 0})
		return
	}
	writeJSON(w, http.StatusOK, m.charts.fetch(ctx, ticker, typ))
}

// handleHistory returns the net-worth series over the requested range, rebuilt
// from historical prices (see history.go).
func (m *Module) handleHistory(w http.ResponseWriter, r *http.Request) {
	rng := parseRange(r.URL.Query().Get("range"))
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	pts, meta, err := m.history(ctx, rng)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not build history"})
		return
	}
	if pts == nil {
		pts = []ChartPoint{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"range": rng.key, "points": pts, "meta": meta})
}

// idParam parses the {id} URL parameter, writing a 400 and returning false on
// failure.
func idParam(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid id"})
		return 0, false
	}
	return id, true
}
