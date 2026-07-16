package networth

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// history.go reconstructs net worth over a time range from REAL historical
// prices, so the hero graph can be viewed by day/week/month/3m/year/5y, and
// feeds the per-stock card trend lines. Prices come from Yahoo Finance's keyless
// v8 chart API (equity) and CoinGecko's market_chart (crypto), sampled at the
// finest resolution the span allows — intraday bars for a day/week/month, daily
// closes beyond. A holding contributes $0 on any date before it was acquired
// (buy date derived from Plaid investment transactions; manual holdings, having
// none, are held throughout). Cash/liabilities move backward through the Plaid
// transaction feed and the series is anchored so its final point equals the live
// headline total (see history()).
//
// ponytail: "full current qty owned since first buy" (single buy date per
// ticker, not share-count-over-time). Upgrade to per-day quantity reconstruction
// if the early-period curve needs to be exact.

// histRange is a parsed range selector carrying the Yahoo range/interval (and
// CoinGecko days) that give the finest resolution for the span.
type histRange struct {
	key       string
	yRange    string // Yahoo `range` param
	yInterval string // Yahoo `interval` param — sub-daily for short ranges
	cgDays    int    // CoinGecko `days` param
}

// parseRange picks the finest resolution Yahoo will serve for each span: intraday
// bars for a day/week/month, daily closes beyond (Yahoo caps intraday at ~60d).
func parseRange(s string) histRange {
	switch s {
	case "1d":
		return histRange{"1d", "1d", "2m", 1}
	case "1w":
		return histRange{"1w", "5d", "15m", 7}
	case "3m":
		return histRange{"3m", "3mo", "1d", 90}
	case "1y":
		return histRange{"1y", "1y", "1d", 365}
	case "5y":
		return histRange{"5y", "5y", "1d", 1825}
	default: // "1m"
		return histRange{"1m", "1mo", "60m", 30}
	}
}

// histFetcher fetches and caches price series (unix seconds → cents).
type histFetcher struct {
	httpc *http.Client
	mu    sync.Mutex
	cache map[string]histEntry
}

type histEntry struct {
	series map[int64]int64
	at     time.Time
}

const histTTL = 6 * time.Hour

func newHistFetcher(httpc *http.Client) *histFetcher {
	return &histFetcher{httpc: httpc, cache: map[string]histEntry{}}
}

// timeSeries returns a ticker's price series (unix seconds → cents) at the
// range's resolution, cached for histTTL. On any fetch error it serves the last
// cached series (possibly nil) — a missing series just means that holding doesn't
// shape the curve, never an error. Keyed by interval (equity) / days (crypto) so
// each resolution caches separately.
func (f *histFetcher) timeSeries(ctx context.Context, ticker, typ string, rng histRange) map[int64]int64 {
	key := typ + ":" + ticker
	if typ == "crypto" {
		key += ":" + strconv.Itoa(rng.cgDays)
	} else {
		key += ":" + rng.yInterval
	}
	f.mu.Lock()
	if e, ok := f.cache[key]; ok && time.Since(e.at) < histTTL {
		s := e.series
		f.mu.Unlock()
		return s
	}
	f.mu.Unlock()

	var (
		series map[int64]int64
		err    error
	)
	if typ == "crypto" {
		series, err = f.fetchCoinGecko(ctx, ticker, rng.cgDays)
	} else {
		series, err = f.fetchYahoo(ctx, ticker, rng.yRange, rng.yInterval)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if err != nil || len(series) == 0 {
		if e, ok := f.cache[key]; ok {
			return e.series
		}
		f.cache[key] = histEntry{series: map[int64]int64{}, at: time.Now()}
		return nil
	}
	f.cache[key] = histEntry{series: series, at: time.Now()}
	return series
}

// fetchYahoo pulls a ticker's price series from Yahoo Finance's public v8 chart
// endpoint (keyless) at the given range/interval. It needs a browser-like
// User-Agent or Yahoo 401s the default Go client. close[] entries can be null
// (holidays/halts) — skipped.
func (f *histFetcher) fetchYahoo(ctx context.Context, ticker, yRange, yInterval string) (map[int64]int64, error) {
	sym := strings.ToUpper(strings.TrimSpace(ticker))
	if sym == "" {
		return nil, fmt.Errorf("empty ticker")
	}
	u := "https://query1.finance.yahoo.com/v8/finance/chart/" + url.PathEscape(sym) +
		"?range=" + yRange + "&interval=" + yInterval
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
		return nil, fmt.Errorf("yahoo: no data for %s", sym)
	}
	r := resp.Chart.Result[0]
	closes := r.Indicators.Quote[0].Close
	out := make(map[int64]int64, len(r.Timestamp))
	for i, ts := range r.Timestamp {
		if i < len(closes) && closes[i] != nil {
			if c := priceToCents(*closes[i]); c > 0 {
				out[ts] = c
			}
		}
	}
	return out, nil
}

// fetchCoinGecko pulls a CoinGecko coin's price series (unix seconds → cents).
// Omitting `interval` lets CoinGecko pick granularity by window: 5-minutely for a
// day, hourly out to ~90 days, daily beyond — matching the equity resolutions.
func (f *histFetcher) fetchCoinGecko(ctx context.Context, id string, days int) (map[int64]int64, error) {
	u := "https://api.coingecko.com/api/v3/coins/" + url.PathEscape(id) +
		"/market_chart?vs_currency=usd&days=" + strconv.Itoa(days)
	var resp struct {
		Prices [][2]float64 `json:"prices"`
	}
	if err := getJSON(ctx, f.httpc, u, &resp); err != nil {
		return nil, err
	}
	out := make(map[int64]int64, len(resp.Prices))
	for _, p := range resp.Prices {
		if c := priceToCents(p[1]); c > 0 {
			out[int64(p[0])/1000] = c // ms → sec
		}
	}
	return out, nil
}

// rangePoints returns a single ticker's price series within the range, ascending
// — used for the per-stock card trend lines.
func (f *histFetcher) rangePoints(ctx context.Context, ticker, typ string, rng histRange) []ChartPoint {
	series := f.timeSeries(ctx, ticker, typ, rng)
	if len(series) == 0 {
		return nil
	}
	pts := make([]ChartPoint, 0, len(series))
	for ts, cents := range series {
		pts = append(pts, ChartPoint{T: ts, Price: cents})
	}
	sort.Slice(pts, func(i, j int) bool { return pts[i].T < pts[j].T })
	return pts
}

// position is one holding for reconstruction: quantity + (for Plaid holdings) a
// buy date before which it contributes nothing.
type position struct {
	ticker  string
	typ     string
	qty     int64     // 1e8-scaled quantity (see money.go)
	buyDate time.Time // zero = held for the whole range (manual holdings)
}

// history reconstructs the net-worth series over the range. The daily invested
// value is rebuilt from historical prices (zeroed before each holding's buy
// date); cash and liabilities are moved backward through the Plaid transaction
// feed; and the whole series is offset so its last point equals the live
// headline total — so the graph always lands on the number shown above it.
func (m *Module) history(ctx context.Context, rng histRange) ([]ChartPoint, map[string]any, error) {
	st, err := m.gather(ctx)
	if err != nil {
		return nil, nil, err
	}

	buyDates := m.cachedBuyDates(ctx)
	txns := m.cachedTxns(ctx)

	// Earliest real activity we can see (first investment buy or first bank
	// transaction). We never reconstruct value before this — otherwise current
	// holdings get smeared back across years the accounts didn't exist.
	var earliest time.Time
	note := func(d time.Time) {
		if !d.IsZero() && (earliest.IsZero() || d.Before(earliest)) {
			earliest = d
		}
	}
	for _, d := range buyDates {
		note(d)
	}
	for _, t := range txns {
		if d, e := time.Parse("2006-01-02", t.Date); e == nil {
			note(d)
		}
	}

	var positions []position
	for _, h := range st.holdings {
		if q, err := parseQty(h.Qty); err == nil && q > 0 {
			positions = append(positions, position{ticker: h.Ticker, typ: h.Type, qty: q})
		}
	}
	for _, a := range st.plaid.Accounts {
		for _, hd := range a.Holdings {
			q, err := parseQty(hd.Qty)
			if err != nil || q <= 0 {
				continue
			}
			// Real buy date if Plaid gives one; otherwise fall back to earliest
			// activity so the holding doesn't appear before the account existed.
			bd := buyDates[strings.ToUpper(hd.Ticker)]
			if bd.IsZero() {
				bd = earliest
			}
			positions = append(positions, position{ticker: hd.Ticker, typ: "equity", qty: q, buyDate: bd})
		}
	}

	meta := map[string]any{"buyDates": len(buyDates), "txns": len(txns), "positions": len(positions)}
	if !earliest.IsZero() {
		meta["earliest"] = earliest.Format("2006-01-02")
	}

	return m.reconstruct(ctx, positions, st.totals, txns, rng, earliest), meta, nil
}

// reconstruct builds the net-worth series over the range at Yahoo's resolution
// for that span. For each sample instant: invested = current holdings valued at
// that instant's real price (zeroed before each holding's buy date), plus cash
// and liabilities moved backward through the Plaid transaction feed. The whole
// series is offset so its final point equals the live headline total, so the
// graph always lands on the number shown above it.
func (m *Module) reconstruct(ctx context.Context, positions []position, cur Totals, txns []plaidTxn, rng histRange, earliest time.Time) []ChartPoint {
	// Per-position price series + the union of every sample timestamp.
	series := make([]map[int64]int64, len(positions))
	tset := map[int64]struct{}{}
	for i, p := range positions {
		series[i] = m.hist.timeSeries(ctx, p.ticker, p.typ, rng)
		for ts := range series[i] {
			tset[ts] = struct{}{}
		}
	}
	if len(tset) == 0 {
		return nil
	}
	times := make([]int64, 0, len(tset))
	for ts := range tset {
		times = append(times, ts)
	}
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })

	// Don't reconstruct before the accounts existed — drop samples earlier than
	// first activity, so current holdings aren't smeared across years the accounts
	// didn't exist. (Yahoo's range already caps the recent end.)
	if !earliest.IsZero() {
		floor := earliest.Truncate(24 * time.Hour).Unix()
		cut := 0
		for cut < len(times) && times[cut] < floor {
			cut++
		}
		times = times[cut:]
	}
	if len(times) == 0 {
		return nil
	}

	// Warm each position's forward-fill with its last known price at or before the
	// first kept sample, so a holding already owned at the window start doesn't
	// begin at zero. Scans the full (unclamped) series, so a daily close from just
	// before the floor seeds the opening value.
	last := make([]int64, len(positions))
	seen := make([]bool, len(positions))
	first := times[0]
	for i := range positions {
		var bestT int64 = -1
		for ts, c := range series[i] {
			if ts <= first && ts > bestT {
				bestT, last[i] = ts, c
			}
		}
		if bestT >= 0 {
			seen[i] = true
		}
	}

	// Suffix sums of transaction amounts by date, so cash/liabilities at a past
	// date D = current ∓ Σ(amounts dated after D). Plaid's amount is positive when
	// money leaves the account, matching backfillHistory's reconstruction.
	sort.Slice(txns, func(i, j int) bool { return txns[i].Date < txns[j].Date })
	n := len(txns)
	dates := make([]string, n)
	depSuf := make([]float64, n+1)
	credSuf := make([]float64, n+1)
	for i := n - 1; i >= 0; i-- {
		dates[i] = txns[i].Date
		depSuf[i] = depSuf[i+1]
		credSuf[i] = credSuf[i+1]
		if txns[i].Kind == "liability" {
			credSuf[i] += txns[i].Amount
		} else {
			depSuf[i] += txns[i].Amount
		}
	}

	pts := make([]ChartPoint, len(times))
	recon := make([]int64, len(times))
	for j, ts := range times {
		t := time.Unix(ts, 0).UTC()
		ds := t.Format("2006-01-02")
		var invested int64
		for i, p := range positions {
			if c, ok := series[i][ts]; ok {
				last[i], seen[i] = c, true
			}
			if !seen[i] {
				continue
			}
			if !p.buyDate.IsZero() && t.Before(p.buyDate.Truncate(24*time.Hour)) {
				continue
			}
			invested += holdingValueCents(p.qty, last[i])
		}
		// Transactions strictly after this day move cash/liabilities.
		idx := sort.Search(n, func(i int) bool { return dates[i] > ds })
		liquid := cur.LiquidCents + int64(math.Round(depSuf[idx]*100))
		liab := cur.LiabilitiesCents - int64(math.Round(credSuf[idx]*100))
		recon[j] = invested + liquid - liab
		pts[j] = ChartPoint{T: ts}
	}
	offset := cur.TotalCents - recon[len(recon)-1]
	for j := range pts {
		pts[j].Price = recon[j] + offset
	}
	return pts
}

// cachedTxns returns the Plaid cash/liability transactions used to move bank
// balances over time, cached for histTTL. Empty (bank held flat) when Plaid has
// nothing or isn't ready.
func (m *Module) cachedTxns(ctx context.Context) []plaidTxn {
	m.buyMu.Lock()
	if m.txns != nil && time.Since(m.txnsAt) < histTTL {
		t := m.txns
		m.buyMu.Unlock()
		return t
	}
	m.buyMu.Unlock()

	txns := []plaidTxn{}
	if st, err := m.plaid.status(ctx); err == nil {
		acctKind := make(map[string]string, len(st.Accounts))
		for _, a := range st.Accounts {
			acctKind[a.ID] = a.Kind
		}
		if t, err := m.plaid.fetchTransactions(ctx, acctKind); err == nil {
			txns = t
		}
	}
	m.buyMu.Lock()
	m.txns = txns
	m.txnsAt = time.Now()
	m.buyMu.Unlock()
	return txns
}

// cachedBuyDates returns the earliest Plaid investment buy date per ticker,
// cached for histTTL. Empty (and harmless) when Plaid investments aren't
// available — holdings then default to held-throughout.
func (m *Module) cachedBuyDates(ctx context.Context) map[string]time.Time {
	m.buyMu.Lock()
	if m.buyDates != nil && time.Since(m.buyAt) < histTTL {
		d := m.buyDates
		m.buyMu.Unlock()
		return d
	}
	m.buyMu.Unlock()

	dates, err := m.plaid.investmentBuyDates(ctx)
	if err != nil || dates == nil {
		dates = map[string]time.Time{}
	}
	m.buyMu.Lock()
	m.buyDates = dates
	m.buyAt = time.Now()
	m.buyMu.Unlock()
	return dates
}

// getJSONBrowser is getJSON with a browser User-Agent — Yahoo Finance rejects
// the default Go client. Errors carry only the status code, never the URL.
func getJSONBrowser(ctx context.Context, httpc *http.Client, u string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Safari/537.36")
	resp, err := httpc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
