package networth

import "strings"

// coinGeckoIDs maps common crypto ticker symbols to their CoinGecko coin ids,
// which is what the price API expects. The owner can type "BTC" and we resolve
// it to "bitcoin"; an unmapped symbol is treated as a raw CoinGecko id so custom
// coins still work (resolveCryptoID).
var coinGeckoIDs = map[string]string{
	"BTC":   "bitcoin",
	"ETH":   "ethereum",
	"SOL":   "solana",
	"BNB":   "binancecoin",
	"XRP":   "ripple",
	"DOGE":  "dogecoin",
	"ADA":   "cardano",
	"AVAX":  "avalanche-2",
	"DOT":   "polkadot",
	"LINK":  "chainlink",
	"MATIC": "matic-network",
	"LTC":   "litecoin",
	"BCH":   "bitcoin-cash",
	"XLM":   "stellar",
	"ALGO":  "algorand",
	"ATOM":  "cosmos",
	"FIL":   "filecoin",
	"VET":   "vechain",
	"THETA": "theta-token",
	"TRX":   "tron",
}

// resolveCryptoID maps a user-entered crypto ticker to a CoinGecko id. A known
// symbol (e.g. "btc") resolves to its id ("bitcoin"); anything else is lowercased
// and treated as an already-correct CoinGecko id, preserving the prior behavior.
func resolveCryptoID(input string) string {
	s := strings.TrimSpace(input)
	if id, ok := coinGeckoIDs[strings.ToUpper(s)]; ok {
		return id
	}
	return strings.ToLower(s)
}
