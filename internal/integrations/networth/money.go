package networth

import (
	"errors"
	"math"
	"math/big"
	"strconv"
	"strings"
)

// Money in Nexus is integer cents (int64); quantities are 1e8-scaled integers
// (qtyScale). Nothing financial is ever a binary float in storage or in the
// running total — parsing and arithmetic stay exact, and floats appear only at
// the very edge (a price provider's JSON number, or a display-only percentage).
//
// ponytail: a dedicated decimal library would also work, but integer cents +
// big.Int for the one multiply keeps the dep-free stack and is exact for the
// magnitudes a personal net worth ever reaches.

const (
	qtyDecimals = 8 // quantity precision (fractional shares / crypto)
	qtyScaleI   = int64(1e8)
)

var errBadNumber = errors.New("not a valid number")

// parseScaled parses a decimal string into an integer scaled by 10^scale.
// It rejects more fractional digits than `scale` rather than silently rounding,
// so owner-entered values are stored exactly. Leading +/- and surrounding space
// are allowed; thousands separators and currency symbols are not.
func parseScaled(s string, scale int) (int64, error) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "$")
	s = strings.ReplaceAll(s, ",", "")
	if s == "" {
		return 0, errBadNumber
	}
	neg := false
	switch s[0] {
	case '-':
		neg, s = true, s[1:]
	case '+':
		s = s[1:]
	}
	intPart, frac, hasDot := strings.Cut(s, ".")
	if hasDot && len(frac) > scale {
		return 0, errBadNumber
	}
	if intPart == "" {
		intPart = "0"
	}
	// Pad the fraction out to `scale` digits, then the combined string is the
	// scaled integer.
	frac = frac + strings.Repeat("0", scale-len(frac))
	digits := intPart + frac
	if !isDigits(digits) {
		return 0, errBadNumber
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return 0, errBadNumber
	}
	if neg {
		n = -n
	}
	return n, nil
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// parseCents parses a money string ("1234.56", "-50", "$1,000") into cents.
func parseCents(s string) (int64, error) { return parseScaled(s, 2) }

// parseQty parses a quantity string ("10", "0.5", "0.12345678") into 1e8 units.
func parseQty(s string) (int64, error) { return parseScaled(s, qtyDecimals) }

// priceToCents converts a provider's float price (dollars per unit) to cents,
// rounding to the nearest cent. ponytail: sub-cent unit prices (micro-cap
// tokens) round to the cent — acceptable for a personal dashboard; switch the
// price unit to a finer scale if those ever matter.
func priceToCents(price float64) int64 {
	if price <= 0 || math.IsNaN(price) || math.IsInf(price, 0) {
		return 0
	}
	return int64(math.Round(price * 100))
}

// holdingValueCents returns qty × unit-price in cents, using big.Int for the
// multiply so a large position can't overflow int64 mid-calculation.
func holdingValueCents(qty1e8, priceCents int64) int64 {
	v := new(big.Int).Mul(big.NewInt(qty1e8), big.NewInt(priceCents))
	v.Div(v, big.NewInt(qtyScaleI))
	return v.Int64()
}

// formatQty renders a 1e8-scaled quantity back to a trimmed decimal string.
func formatQty(qty1e8 int64) string {
	neg := qty1e8 < 0
	if neg {
		qty1e8 = -qty1e8
	}
	whole := qty1e8 / qtyScaleI
	frac := qty1e8 % qtyScaleI
	out := strconv.FormatInt(whole, 10)
	if frac != 0 {
		f := strconv.FormatInt(frac, 10)
		f = strings.Repeat("0", qtyDecimals-len(f)) + f
		out += "." + strings.TrimRight(f, "0")
	}
	if neg {
		out = "-" + out
	}
	return out
}

// formatMoney renders cents as a "$1,234.56" display string (negatives as
// "-$1,234.56"). Display only — never used for further math.
func formatMoney(cents int64) string {
	neg := cents < 0
	if neg {
		cents = -cents
	}
	dollars := cents / 100
	rem := cents % 100
	out := "$" + withThousands(dollars) + "." + twoDigits(rem)
	if neg {
		out = "-" + out
	}
	return out
}

func twoDigits(n int64) string {
	s := strconv.FormatInt(n, 10)
	if len(s) < 2 {
		s = "0" + s
	}
	return s
}

func withThousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	pre := len(s) % 3
	if pre > 0 {
		b.WriteString(s[:pre])
		if len(s) > pre {
			b.WriteByte(',')
		}
	}
	for i := pre; i < len(s); i += 3 {
		b.WriteString(s[i : i+3])
		if i+3 < len(s) {
			b.WriteByte(',')
		}
	}
	return b.String()
}
