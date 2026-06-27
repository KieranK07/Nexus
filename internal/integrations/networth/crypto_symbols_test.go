package networth

import "testing"

func TestResolveCryptoID(t *testing.T) {
	cases := map[string]string{
		"BTC":      "bitcoin",  // known symbol, upper
		"btc":      "bitcoin",  // known symbol, lower
		" Eth ":    "ethereum", // trimmed + cased
		"MATIC":    "matic-network",
		"bitcoin":  "bitcoin",  // already an id → passthrough (lowercased)
		"SomeCoin": "somecoin", // unknown → raw id, lowercased
	}
	for in, want := range cases {
		if got := resolveCryptoID(in); got != want {
			t.Errorf("resolveCryptoID(%q) = %q, want %q", in, got, want)
		}
	}
}
