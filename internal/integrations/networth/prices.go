package networth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"nexus/internal/audit"
)

// Quote holds the current and open (start-of-day) price for a ticker.
// OpenCents is 0 when the provider does not supply an open price — in that case
// HasDayChange stays false in the UI.
type Quote struct {
	Cents     int64
	OpenCents int64
}

// PriceProvider fetches the latest quotes (current + open price in cents) for a
// set of tickers. Tickers it can't resolve are simply omitted from the result —
// a partial map is fine. Errors are transient: callers fall back to the
// last-known cached price.
type PriceProvider interface {
	Fetch(ctx context.Context, tickers []string) (map[string]Quote, error)
}

const priceTTL = 5 * time.Minute

// pricer resolves equity and crypto prices, caching each ticker for priceTTL so
// the dashboard's per-load Data call doesn't hammer the upstream APIs. A failed
// fetch never propagates: it logs to the audit trail and the last-known price
// (if any) is used; tickers with no known price are left out, and the UI shows
// "–" for them.
type pricer struct {
	equity PriceProvider // nil when no equity API key is configured
	crypto PriceProvider // CoinGecko (no key required)
	audit  *audit.Logger

	mu    sync.Mutex
	cache map[string]cacheEntry
}

type cacheEntry struct {
	Quote
	at time.Time
}

func newPricer(finnhubKey, twelveKey string, auditor *audit.Logger, httpc *http.Client) *pricer {
	var eq PriceProvider
	switch {
	case finnhubKey != "":
		eq = &finnhubProvider{key: finnhubKey, http: httpc}
	case twelveKey != "":
		eq = &twelveDataProvider{key: twelveKey, http: httpc}
	}
	return &pricer{
		equity: eq,
		crypto: &coinGeckoProvider{http: httpc},
		audit:  auditor,
		cache:  map[string]cacheEntry{},
	}
}

// equityConfigured reports whether a live equity price source exists.
func (p *pricer) equityConfigured() bool { return p.equity != nil }

// prices resolves current and open prices for the given equity tickers and
// crypto ids, consulting the cache first and only fetching what's stale/missing.
// The returned map omits anything that couldn't be resolved live or from cache.
func (p *pricer) prices(ctx context.Context, equityTickers, cryptoIDs []string) map[string]Quote {
	res := map[string]Quote{}
	p.resolve(ctx, "equity", p.equity, equityTickers, res)
	p.resolve(ctx, "crypto", p.crypto, cryptoIDs, res)
	return res
}

func (p *pricer) resolve(ctx context.Context, kind string, prov PriceProvider, tickers []string, res map[string]Quote) {
	if len(tickers) == 0 {
		return
	}
	now := time.Now()

	// Serve fresh cache hits; collect the rest as "need to fetch".
	var need []string
	p.mu.Lock()
	for _, t := range tickers {
		if e, ok := p.cache[t]; ok && now.Sub(e.at) < priceTTL {
			res[t] = e.Quote
		} else {
			need = append(need, t)
		}
	}
	p.mu.Unlock()
	if len(need) == 0 {
		return
	}

	// No provider (e.g. no equity key) — fall back to any stale cached value.
	if prov == nil {
		p.fillStale(need, res)
		return
	}

	got, err := prov.Fetch(ctx, need)
	if err != nil {
		// Log the event, never the key (provider errors carry only ticker/status).
		p.audit.LogEvent(ctx, audit.EventStateChange,
			fmt.Sprintf("networth: %s price fetch failed (%v)", kind, err))
		p.fillStale(need, res)
		return
	}

	p.mu.Lock()
	for t, q := range got {
		p.cache[t] = cacheEntry{Quote: q, at: now}
		res[t] = q
	}
	p.mu.Unlock()

	// Anything still unresolved (provider omitted it) gets a stale value if known.
	var stillMissing []string
	for _, t := range need {
		if _, ok := res[t]; !ok {
			stillMissing = append(stillMissing, t)
		}
	}
	p.fillStale(stillMissing, res)
}

// fillStale uses last-known cached quotes (ignoring TTL) for tickers we couldn't
// refresh, so a transient API outage shows yesterday's number rather than "–".
func (p *pricer) fillStale(tickers []string, res map[string]Quote) {
	if len(tickers) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, t := range tickers {
		if e, ok := p.cache[t]; ok {
			res[t] = e.Quote
		}
	}
}

// --- providers ---

// finnhubProvider uses Finnhub's /quote endpoint (one symbol per request).
// It captures both the current price (c) and the day open (o) for the
// day-change display in the UI.
type finnhubProvider struct {
	key  string
	http *http.Client
}

func (f *finnhubProvider) Fetch(ctx context.Context, tickers []string) (map[string]Quote, error) {
	out := map[string]Quote{}
	for _, t := range tickers {
		u := "https://finnhub.io/api/v1/quote?symbol=" + url.QueryEscape(t) + "&token=" + url.QueryEscape(f.key)
		var q struct {
			C float64 `json:"c"` // current price
			O float64 `json:"o"` // open price of current trading session
		}
		if err := getJSON(ctx, f.http, u, &q); err != nil {
			return out, fmt.Errorf("finnhub %s: %w", t, err)
		}
		if c := priceToCents(q.C); c > 0 {
			out[t] = Quote{Cents: c, OpenCents: priceToCents(q.O)}
		}
	}
	return out, nil
}

// twelveDataProvider uses Twelve Data's /price endpoint (one symbol per request).
// It does not provide an open price, so OpenCents is always 0.
type twelveDataProvider struct {
	key  string
	http *http.Client
}

func (d *twelveDataProvider) Fetch(ctx context.Context, tickers []string) (map[string]Quote, error) {
	out := map[string]Quote{}
	for _, t := range tickers {
		u := "https://api.twelvedata.com/price?symbol=" + url.QueryEscape(t) + "&apikey=" + url.QueryEscape(d.key)
		var p struct {
			Price string `json:"price"`
		}
		if err := getJSON(ctx, d.http, u, &p); err != nil {
			return out, fmt.Errorf("twelvedata %s: %w", t, err)
		}
		if p.Price == "" {
			continue
		}
		if v, err := strconv.ParseFloat(p.Price, 64); err == nil {
			if c := priceToCents(v); c > 0 {
				out[t] = Quote{Cents: c} // OpenCents unknown for Twelve Data
			}
		}
	}
	return out, nil
}

// coinGeckoProvider uses CoinGecko's public simple/price endpoint (batched, no
// key). Crypto "tickers" are CoinGecko coin ids (e.g. "bitcoin", "ethereum").
// include_24hr_change=true provides the 24h percentage change, from which we
// approximate the session open price for the day-change display.
type coinGeckoProvider struct {
	http *http.Client
}

func (g *coinGeckoProvider) Fetch(ctx context.Context, ids []string) (map[string]Quote, error) {
	u := "https://api.coingecko.com/api/v3/simple/price?ids=" +
		url.QueryEscape(strings.Join(ids, ",")) + "&vs_currencies=usd&include_24hr_change=true"
	var body map[string]struct {
		USD      float64 `json:"usd"`
		USD24hCh float64 `json:"usd_24h_change"` // percent, e.g. 1.5 means +1.5%
	}
	if err := getJSON(ctx, g.http, u, &body); err != nil {
		return nil, fmt.Errorf("coingecko: %w", err)
	}
	out := map[string]Quote{}
	for id, v := range body {
		cents := priceToCents(v.USD)
		if cents <= 0 {
			continue
		}
		var openCents int64
		// ponytail: 24h change ≠ calendar-day change, but it's the only open
		// approximation available on the free CoinGecko tier.
		if v.USD24hCh != 0 {
			openCents = priceToCents(v.USD / (1 + v.USD24hCh/100))
		}
		out[id] = Quote{Cents: cents, OpenCents: openCents}
	}
	return out, nil
}

// getJSON GETs a URL and decodes the JSON body. Errors carry only the status
// code — never the URL, which contains the API key.
func getJSON(ctx context.Context, httpc *http.Client, u string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	resp, err := httpc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
