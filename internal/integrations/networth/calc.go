package networth

import "fmt"

// HoldingValue is a holding plus its resolved live value for the detail view.
type HoldingValue struct {
	Holding
	PriceCents     int64  `json:"priceCents"`
	Price          string `json:"price"`        // formatted, or "–" when unknown
	ValueCents     int64  `json:"valueCents"`
	Value          string `json:"value"`        // formatted, or "–" when unknown
	Priced         bool   `json:"priced"`       // false when no live/last-known price
	DayChangeCents int64  `json:"dayChangeCents"`
	DayChange      string `json:"dayChange"`    // e.g. "+$12.34", or "" when unknown
	DayChangePct   string `json:"dayChangePct"` // e.g. "+0.50%", or "" when unknown
	DayChangePos   bool   `json:"dayChangePos"`
	HasDayChange   bool   `json:"hasDayChange"` // false when open price unavailable
}

// compute folds holdings (valued at live prices) and manual balances into the
// four headline totals, and returns the per-holding breakdown for the detail
// view. A holding whose price is unknown contributes 0 to the invested total and
// is flagged Priced=false, so a missing price degrades the figure rather than
// crashing the module.
func compute(holdings []Holding, prices map[string]Quote, balances []Balance) (Totals, []HoldingValue) {
	var t Totals
	vals := make([]HoldingValue, 0, len(holdings))

	for _, h := range holdings {
		hv := HoldingValue{Holding: h, Price: "–", Value: "–"}
		qty, err := parseQty(h.Qty)
		if err == nil {
			if q, ok := prices[h.Ticker]; ok {
				v := holdingValueCents(qty, q.Cents)
				hv.PriceCents = q.Cents
				hv.Price = formatMoney(q.Cents)
				hv.ValueCents = v
				hv.Value = formatMoney(v)
				hv.Priced = true
				t.InvestedCents += v

				// Day change: compare current price to the session open.
				// OpenCents is 0 when the provider didn't supply one (e.g. Twelve Data).
				if q.OpenCents > 0 {
					delta := q.Cents - q.OpenCents
					hv.DayChangeCents = delta
					hv.DayChangePos = delta >= 0
					hv.HasDayChange = true
					mag := delta
					if mag < 0 {
						mag = -mag
					}
					sign := "+"
					if delta < 0 {
						sign = "-"
					}
					hv.DayChange = sign + formatMoney(mag)
					hv.DayChangePct = fmt.Sprintf("%+.2f%%", float64(delta)/float64(q.OpenCents)*100)
				}
			}
		}
		vals = append(vals, hv)
	}

	for _, b := range balances {
		switch b.Kind {
		case "cash":
			t.LiquidCents += b.AmountCents
		case "liability":
			t.LiabilitiesCents += b.AmountCents
		}
	}

	t.TotalCents = t.InvestedCents + t.LiquidCents - t.LiabilitiesCents
	return t, vals
}

// splitTickers separates holdings into equity tickers and crypto ids for the
// two price providers.
func splitTickers(holdings []Holding) (equity, crypto []string) {
	seenEq, seenCr := map[string]bool{}, map[string]bool{}
	for _, h := range holdings {
		switch h.Type {
		case "crypto":
			if !seenCr[h.Ticker] {
				seenCr[h.Ticker] = true
				crypto = append(crypto, h.Ticker)
			}
		default:
			if !seenEq[h.Ticker] {
				seenEq[h.Ticker] = true
				equity = append(equity, h.Ticker)
			}
		}
	}
	return equity, crypto
}
