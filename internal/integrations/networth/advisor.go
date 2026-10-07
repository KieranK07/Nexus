package networth

import (
	"context"
	"fmt"
	"strings"
)

// advisor.go is the read surface the ADVISOR module builds its financial
// snapshot from. It exposes the same gather() the tab uses, so the advisor's
// numbers always match NET WORTH, and the same cached pricer for live quotes.

// Current is the live net-worth picture: headline totals, manually-entered
// holdings valued at live prices, manual balances, and Plaid accounts (with
// their per-security positions).
type Current struct {
	Totals   Totals
	Holdings []HoldingValue
	Balances []Balance
	Accounts []PlaidAccount
	// BalancesCounted is false when Plaid is linked: gather() then excludes the
	// manual cash/liability balances from the totals so they don't double-count.
	BalancesCounted bool
}

// Current returns the live net-worth picture.
func (m *Module) Current(ctx context.Context) (Current, error) {
	st, err := m.gather(ctx)
	if err != nil {
		return Current{}, err
	}
	return Current{
		Totals:          st.totals,
		Holdings:        st.holdings,
		Balances:        st.balances,
		Accounts:        st.plaid.Accounts,
		BalancesCounted: len(st.plaid.Accounts) == 0,
	}, nil
}

// LiveQuote returns the current price of a ticker through the shared pricer
// (5-minute cache, last-known fallback). A known crypto symbol (BTC) goes to
// CoinGecko; anything else is an equity. With no equity key configured, or a
// provider miss, it falls back to Yahoo's keyless intraday chart.
func (m *Module) LiveQuote(ctx context.Context, ticker string) (Quote, string, error) {
	t := strings.TrimSpace(ticker)
	if id, ok := coinGeckoIDs[strings.ToUpper(t)]; ok {
		if q, ok := m.pricer.prices(ctx, nil, []string{id})[id]; ok {
			return q, "crypto", nil
		}
		return Quote{}, "crypto", fmt.Errorf("no price for %s", t)
	}
	t = strings.ToUpper(t)
	if q, ok := m.pricer.prices(ctx, []string{t}, nil)[t]; ok {
		return q, "equity", nil
	}
	if pts := m.hist.rangePoints(ctx, t, "equity", parseRange("1d")); len(pts) > 0 {
		return Quote{Cents: pts[len(pts)-1].Price}, "equity", nil
	}
	return Quote{}, "equity", fmt.Errorf("no price for %s", t)
}

// ParseCents parses a decimal string ("1234.56") to exact integer cents.
func ParseCents(s string) (int64, error) { return parseCents(strings.TrimSpace(s)) }

// FormatMoney renders cents as "$1,234.56". Display only.
func FormatMoney(cents int64) string { return formatMoney(cents) }
