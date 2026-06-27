package networth

import "testing"

func TestParseCents(t *testing.T) {
	cases := []struct {
		in   string
		want int64
		ok   bool
	}{
		{"0", 0, true},
		{"1234.56", 123456, true},
		{"1234", 123400, true},
		{"$1,000.00", 100000, true},
		{"-50.25", -5025, true},
		{".5", 50, true},
		{"1234.567", 0, false}, // too many decimals — rejected, never silently rounded
		{"abc", 0, false},
		{"", 0, false},
	}
	for _, c := range cases {
		got, err := parseCents(c.in)
		if c.ok != (err == nil) || (c.ok && got != c.want) {
			t.Errorf("parseCents(%q) = (%d, %v), want (%d, ok=%v)", c.in, got, err, c.want, c.ok)
		}
	}
}

func TestParseAndFormatQty(t *testing.T) {
	for _, c := range []struct {
		in   string
		want int64
		out  string
	}{
		{"10", 10 * qtyScaleI, "10"},
		{"0.5", qtyScaleI / 2, "0.5"},
		{"0.12345678", 12345678, "0.12345678"},
	} {
		got, err := parseQty(c.in)
		if err != nil || got != c.want {
			t.Fatalf("parseQty(%q) = (%d, %v), want %d", c.in, got, err, c.want)
		}
		if out := formatQty(got); out != c.out {
			t.Errorf("formatQty(%d) = %q, want %q", got, out, c.out)
		}
	}
}

func TestHoldingValueCents(t *testing.T) {
	// 10 shares @ $150.25 = $1502.50 = 150250 cents — exact, no float drift.
	qty, _ := parseQty("10")
	if v := holdingValueCents(qty, priceToCents(150.25)); v != 150250 {
		t.Errorf("10 × $150.25 = %d cents, want 150250", v)
	}
	// 0.12345678 BTC @ $60,000.50.
	qty, _ = parseQty("0.12345678")
	got := holdingValueCents(qty, priceToCents(60000.50))
	if want := int64(740746); got != want { // 0.12345678 × 6000050c / 1e8 = 740746.85 → trunc
		t.Errorf("BTC value = %d cents, want %d", got, want)
	}
}

func TestFormatMoney(t *testing.T) {
	for _, c := range []struct {
		cents int64
		want  string
	}{
		{0, "$0.00"},
		{5, "$0.05"},
		{123456, "$1,234.56"},
		{100000000, "$1,000,000.00"},
		{-5025, "-$50.25"},
	} {
		if got := formatMoney(c.cents); got != c.want {
			t.Errorf("formatMoney(%d) = %q, want %q", c.cents, got, c.want)
		}
	}
}
