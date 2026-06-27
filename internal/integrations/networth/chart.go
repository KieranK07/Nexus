package networth

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"
)

const chartTTL = 5 * time.Minute

// ChartPoint is one normalized intraday price sample: unix timestamp + cents.
type ChartPoint struct {
	T     int64 `json:"t"`     // unix seconds
	Price int64 `json:"price"` // cents
}

// ChartResponse is returned by GET /api/networth/chart/{ticker}.
type ChartResponse struct {
	Points []ChartPoint `json:"points"`
	Stale  bool         `json:"stale"`  // true when serving a cached/stale result
	NoData bool         `json:"noData"` // true when market is closed or no key set
}

type chartCacheEntry struct {
	points []ChartPoint
	at     time.Time
}

// chartFetcher manages the per-ticker intraday chart cache. Keyed by
// "<type>:<ticker>", e.g. "equity:AAPL" or "crypto:bitcoin".
type chartFetcher struct {
	finnhubKey string
	httpc      *http.Client

	mu    sync.Mutex
	cache map[string]chartCacheEntry
}

func newChartFetcher(finnhubKey string, httpc *http.Client) *chartFetcher {
	return &chartFetcher{
		finnhubKey: finnhubKey,
		httpc:      httpc,
		cache:      map[string]chartCacheEntry{},
	}
}

// fetch returns the intraday chart for the given ticker and type, using the
// cache when fresh. On fetch error it serves the last cached result (stale=true)
// rather than an error — markets close, Finnhub rate-limits on the free tier.
func (f *chartFetcher) fetch(ctx context.Context, ticker, typ string) ChartResponse {
	key := typ + ":" + ticker

	f.mu.Lock()
	if e, ok := f.cache[key]; ok && time.Since(e.at) < chartTTL {
		pts := e.points
		f.mu.Unlock()
		return ChartResponse{Points: pts, NoData: len(pts) == 0}
	}
	f.mu.Unlock()

	var (
		pts []ChartPoint
		err error
	)
	switch typ {
	case "equity":
		pts, err = f.fetchEquity(ctx, ticker)
	case "crypto":
		pts, err = f.fetchCrypto(ctx, ticker)
	default:
		return ChartResponse{NoData: true}
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if err != nil {
		if e, ok := f.cache[key]; ok {
			return ChartResponse{Points: e.points, Stale: true, NoData: len(e.points) == 0}
		}
		return ChartResponse{NoData: true}
	}

	f.cache[key] = chartCacheEntry{points: pts, at: time.Now()}
	return ChartResponse{Points: pts, NoData: len(pts) == 0}
}

// fetchEquity hits Finnhub's candle endpoint for 5-min bars since midnight UTC.
// Returns nil points (not an error) when Finnhub reports "no_data" (market closed).
func (f *chartFetcher) fetchEquity(ctx context.Context, ticker string) ([]ChartPoint, error) {
	if f.finnhubKey == "" {
		return nil, fmt.Errorf("no finnhub key")
	}
	now := time.Now().UTC()
	from := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).Unix()
	u := fmt.Sprintf(
		"https://finnhub.io/api/v1/stock/candle?symbol=%s&resolution=5&from=%d&to=%d&token=%s",
		url.QueryEscape(ticker), from, now.Unix(), url.QueryEscape(f.finnhubKey),
	)
	var resp struct {
		S string    `json:"s"` // "ok" | "no_data"
		T []int64   `json:"t"` // unix timestamps
		C []float64 `json:"c"` // close prices
	}
	if err := getJSON(ctx, f.httpc, u, &resp); err != nil {
		return nil, err
	}
	if resp.S != "ok" || len(resp.T) == 0 {
		return nil, nil // market closed / no_data — graceful, not an error
	}
	pts := make([]ChartPoint, 0, len(resp.T))
	for i, t := range resp.T {
		if i < len(resp.C) {
			if c := priceToCents(resp.C[i]); c > 0 {
				pts = append(pts, ChartPoint{T: t, Price: c})
			}
		}
	}
	return pts, nil
}

// fetchCrypto hits CoinGecko's market_chart endpoint (days=1, free, no key).
// CoinGecko returns timestamps in milliseconds; we convert to unix seconds.
func (f *chartFetcher) fetchCrypto(ctx context.Context, id string) ([]ChartPoint, error) {
	u := "https://api.coingecko.com/api/v3/coins/" + url.PathEscape(id) +
		"/market_chart?vs_currency=usd&days=1"
	var resp struct {
		Prices [][2]float64 `json:"prices"` // [timestamp_ms, price_usd]
	}
	if err := getJSON(ctx, f.httpc, u, &resp); err != nil {
		return nil, err
	}
	pts := make([]ChartPoint, 0, len(resp.Prices))
	for _, p := range resp.Prices {
		t := int64(p[0]) / 1000 // ms → sec
		if c := priceToCents(p[1]); c > 0 {
			pts = append(pts, ChartPoint{T: t, Price: c})
		}
	}
	return pts, nil
}
