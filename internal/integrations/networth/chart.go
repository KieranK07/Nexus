package networth

import (
	"context"
	"net/http"
	"net/url"
	"strings"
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

// fetchEquity pulls the latest trading session's 2-minute bars from Yahoo
// Finance's v8 chart endpoint (keyless, browser UA). Unlike Finnhub's candle
// endpoint (premium + returns no_data off-hours), Yahoo returns the last
// session's bars even when the market is closed, so the intraday line always
// renders. Returns nil points (not an error) when Yahoo has nothing.
func (f *chartFetcher) fetchEquity(ctx context.Context, ticker string) ([]ChartPoint, error) {
	sym := strings.ToUpper(strings.TrimSpace(ticker))
	if sym == "" {
		return nil, nil
	}
	u := "https://query1.finance.yahoo.com/v8/finance/chart/" + url.PathEscape(sym) +
		"?range=1d&interval=2m"
	var resp struct {
		Chart struct {
			Result []struct {
				Timestamp  []int64 `json:"timestamp"`
				Indicators struct {
					Quote []struct {
						Close []*float64 `json:"close"`
					} `json:"quote"`
				} `json:"indicators"`
			} `json:"result"`
		} `json:"chart"`
	}
	if err := getJSONBrowser(ctx, f.httpc, u, &resp); err != nil {
		return nil, err
	}
	if len(resp.Chart.Result) == 0 || len(resp.Chart.Result[0].Indicators.Quote) == 0 {
		return nil, nil
	}
	r := resp.Chart.Result[0]
	closes := r.Indicators.Quote[0].Close
	pts := make([]ChartPoint, 0, len(r.Timestamp))
	for i, t := range r.Timestamp {
		if i < len(closes) && closes[i] != nil {
			if c := priceToCents(*closes[i]); c > 0 {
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
