package networth

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"nexus/internal/audit"
	"nexus/internal/db"
)

// TestComputeMissingPrice proves a holding with no resolvable price contributes
// 0 to Invested (and is flagged) rather than crashing, while cash and liabilities
// still produce the right total.
func TestComputeMissingPrice(t *testing.T) {
	holdings := []Holding{
		{Ticker: "AAPL", Qty: "10", Type: "equity"}, // no price provided
		{Ticker: "MSFT", Qty: "2", Type: "equity"},  // priced
	}
	prices := map[string]Quote{"MSFT": {Cents: 40000}} // $400.00
	balances := []Balance{
		{Label: "Checking", AmountCents: 100000, Kind: "cash"}, // +$1,000
		{Label: "Card", AmountCents: 20000, Kind: "liability"}, // -$200
	}

	totals, hv := compute(holdings, prices, balances)

	if totals.InvestedCents != 80000 { // only MSFT: 2 × $400 = $800
		t.Errorf("invested = %d, want 80000", totals.InvestedCents)
	}
	if totals.LiquidCents != 100000 || totals.LiabilitiesCents != 20000 {
		t.Errorf("liquid/liabilities = %d/%d", totals.LiquidCents, totals.LiabilitiesCents)
	}
	if totals.TotalCents != 80000+100000-20000 {
		t.Errorf("total = %d, want %d", totals.TotalCents, 80000+100000-20000)
	}
	// AAPL is unpriced, MSFT priced.
	var aapl, msft HoldingValue
	for _, h := range hv {
		switch h.Ticker {
		case "AAPL":
			aapl = h
		case "MSFT":
			msft = h
		}
	}
	if aapl.Priced || aapl.Value != "–" {
		t.Errorf("AAPL should be unpriced, got %+v", aapl)
	}
	if !msft.Priced || msft.ValueCents != 80000 {
		t.Errorf("MSFT value = %d (priced=%v), want 80000", msft.ValueCents, msft.Priced)
	}
}

// TestStaleness proves a manual balance older than the threshold flips stale on.
func TestStaleness(t *testing.T) {
	database := openDB(t)
	s := &store{db: database.DB}
	ctx := context.Background()

	// No balances → never stale.
	if _, has, err := s.staleness(ctx); err != nil || has {
		t.Fatalf("empty staleness: has=%v err=%v", has, err)
	}

	// Insert a balance last updated 10 days ago.
	_, err := database.Exec(
		`INSERT INTO manual_balances (label, amount_cents, kind, updated_at)
		 VALUES ('Old', 100, 'cash', strftime('%Y-%m-%dT%H:%M:%fZ','now','-10 days'))`)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	days, has, err := s.staleness(ctx)
	if err != nil || !has {
		t.Fatalf("staleness: has=%v err=%v", has, err)
	}
	if days <= staleAfterDays {
		t.Errorf("days = %.1f, want > %d (stale)", days, staleAfterDays)
	}
}

// TestPricerFallback proves: no equity provider → equity tickers are simply
// absent (UI shows "–"); and a provider error falls back to the last-known
// cached price instead of dropping the ticker.
func TestPricerFallback(t *testing.T) {
	database := openDB(t)
	auditor := audit.New(database.DB)
	fake := &fakeProvider{quotes: map[string]Quote{"bitcoin": {Cents: 6000000}}}
	p := &pricer{equity: nil, crypto: fake, audit: auditor, cache: map[string]cacheEntry{}}
	ctx := context.Background()

	// Equity with no provider and no cache → omitted; crypto resolves live.
	res := p.prices(ctx, []string{"AAPL"}, []string{"bitcoin"})
	if _, ok := res["AAPL"]; ok {
		t.Error("AAPL should be absent with no equity provider")
	}
	if res["bitcoin"].Cents != 6000000 {
		t.Errorf("bitcoin = %d, want 6000000", res["bitcoin"].Cents)
	}

	// Age the cache past the TTL and make the provider fail: the last-known price
	// must still be served.
	p.cache["bitcoin"] = cacheEntry{Quote: Quote{Cents: 6000000}, at: time.Now().Add(-10 * time.Minute)}
	fake.err = errors.New("boom")
	res = p.prices(ctx, nil, []string{"bitcoin"})
	if res["bitcoin"].Cents != 6000000 {
		t.Errorf("stale fallback bitcoin = %d, want 6000000", res["bitcoin"].Cents)
	}
}

func TestEquityConfigured(t *testing.T) {
	if !newPricer("finnhub-key", "", nil, nil).equityConfigured() {
		t.Error("expected equity configured with a Finnhub key")
	}
	if newPricer("", "", nil, nil).equityConfigured() {
		t.Error("expected equity NOT configured with no keys")
	}
}

type fakeProvider struct {
	quotes map[string]Quote
	err    error
}

func (f *fakeProvider) Fetch(_ context.Context, tickers []string) (map[string]Quote, error) {
	if f.err != nil {
		return nil, f.err
	}
	out := map[string]Quote{}
	for _, t := range tickers {
		if q, ok := f.quotes[t]; ok {
			out[t] = q
		}
	}
	return out, nil
}

func openDB(t *testing.T) *db.DB {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "nw.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}
