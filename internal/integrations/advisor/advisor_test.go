package advisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"nexus/internal/db"
	"nexus/internal/integrations/networth"
)

// fixture is a realistic picture: a Roth with idle cash, a taxable brokerage
// heavy in NVDA, two earmarked vaults, checking, a credit card, and a manual
// crypto holding. Plaid is linked, so manual balances aren't counted.
func fixture() networth.Current {
	ph := func(t string, priceC, valueC int64) networth.PlaidHolding {
		return networth.PlaidHolding{Ticker: t, Qty: "1", PriceCents: priceC, ValueCents: valueC}
	}
	gld := ph("GLD", 25000, 100000)
	basis := int64(80000)
	gld.CostBasisCents = &basis
	return networth.Current{
		Totals: networth.Totals{InvestedCents: 1_550_000, LiquidCents: 900_000, LiabilitiesCents: 50_000, TotalCents: 2_400_000},
		Accounts: []networth.PlaidAccount{
			{ID: "roth", Institution: "Fidelity", Name: "Roth IRA", Kind: "invested", Subtype: "roth", BalanceCents: 1_000_000,
				Holdings: []networth.PlaidHolding{ph("VOO", 60000, 600_000), ph("NVDA", 20000, 200_000)}},
			{ID: "brk", Institution: "Robinhood", Name: "Individual", Kind: "invested", Subtype: "brokerage", BalanceCents: 500_000,
				Holdings: []networth.PlaidHolding{ph("NVDA", 20000, 300_000), gld, ph("AAPL", 20000, 100_000)}},
			{ID: "austria", Institution: "SoFi", Name: "Vault: Austria", Kind: "cash", Subtype: "savings", BalanceCents: 300_000},
			{ID: "ef", Institution: "SoFi", Name: "Vault: Emergency", Kind: "cash", Subtype: "savings", BalanceCents: 500_000},
			{ID: "chk", Institution: "SoFi", Name: "Checking", Kind: "cash", Subtype: "checking", BalanceCents: 100_000},
			{ID: "card", Institution: "Chase", Name: "Freedom", Kind: "liability", Subtype: "credit card", BalanceCents: 50_000},
		},
		Holdings: []networth.HoldingValue{{
			Holding: networth.Holding{Ticker: "bitcoin", Qty: "0.01", Type: "crypto", Label: "Coinbase"},
			Price:   "$50,000.00", PriceCents: 5_000_000, Value: "$500.00", ValueCents: 50_000, Priced: true,
		}},
		Balances: []networth.Balance{{ID: 1, Label: "Old cash", AmountCents: 1, Kind: "cash"}},
	}
}

var testNow = time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)

func fixtureInput() snapInput {
	cur := int64(200_000)
	return snapInput{
		Now: testNow,
		Cur: fixture(),
		Labels: map[string]label{
			"plaid:austria": {Purpose: "Austria trip, June 2027", Earmarked: true},
			"plaid:ef":      {Purpose: "Emergency fund", Earmarked: true},
		},
		Targets: []target{
			{AccountRef: "plaid:roth", Key: "VXUS", TargetBP: 3000},
			{AccountRef: "", Key: "us_equity", TargetBP: 6000},
		},
		Goals: []goal{
			{ID: 1, Name: "Austria", TargetCents: 400_000, TargetDate: "2027-06-01", AccountRef: "plaid:austria", Priority: 1, CreatedAt: "2026-01-01T00:00:00Z"},
			{ID: 2, Name: "Max Roth 2026", TargetCents: 700_000, TargetDate: "2026-12-31", Priority: 1, CurrentCents: &cur, CreatedAt: "2026-01-01T00:00:00Z"},
		},
		Income: []income{{ID: 1, Source: "TA job", AmountCents: 100_000, Frequency: "biweekly"}},
		Trend:  []trendPoint{{At: "2026-07-09T12:00:00Z", TotalCents: 2_000_000}, {At: "2026-09-30T12:00:00Z", TotalCents: 2_300_000}},
	}
}

func find[T any](t *testing.T, xs []T, match func(T) bool) T {
	t.Helper()
	for _, x := range xs {
		if match(x) {
			return x
		}
	}
	t.Fatalf("not found")
	var zero T
	return zero
}

func hasFlag(s Snapshot, sub string) bool {
	for _, f := range s.Flags {
		if strings.Contains(f, sub) {
			return true
		}
	}
	return false
}

func TestBuildSnapshot(t *testing.T) {
	s := buildSnapshot(fixtureInput())

	// Cash: earmarked vaults are carved out of what's deployable.
	if s.LiquidCash != "$9,000.00" || s.EarmarkedCash != "$8,000.00" || s.DeployableCash != "$1,000.00" {
		t.Errorf("cash = %s liquid / %s earmarked / %s deployable", s.LiquidCash, s.EarmarkedCash, s.DeployableCash)
	}
	if s.NetWorth != "$24,000.00" {
		t.Errorf("net worth = %s", s.NetWorth)
	}

	roth := find(t, s.Accounts, func(a snapAccount) bool { return a.Ref == "plaid:roth" })
	if roth.Type != "retirement" || roth.TaxTreatment != "roth" || roth.UninvestedCash != "$2,000.00" {
		t.Errorf("roth = %+v", roth)
	}
	if a := find(t, s.Accounts, func(a snapAccount) bool { return a.Ref == "plaid:brk" }); a.Type != "brokerage" || a.TaxTreatment != "taxable" {
		t.Errorf("brokerage = %+v", a)
	}
	if a := find(t, s.Accounts, func(a snapAccount) bool { return a.Ref == "holdings:Coinbase" }); a.Type != "crypto" {
		t.Errorf("manual crypto = %+v", a)
	}
	if a := find(t, s.Accounts, func(a snapAccount) bool { return a.Ref == "plaid:austria" }); !a.Earmarked || a.Purpose == "" {
		t.Errorf("austria vault label lost: %+v", a)
	}
	if len(s.CreditCards) != 1 || s.CreditCards[0].Balance != "$500.00" {
		t.Errorf("credit cards = %+v", s.CreditCards)
	}

	// Concentration: NVDA is $5,000 of $15,500 invested, across two accounts.
	nvda := find(t, s.SingleStocks, func(b bucket) bool { return b.Name == "NVDA" })
	if nvda.Pct != 32.3 || nvda.PctNW != 20.8 {
		t.Errorf("NVDA concentration = %+v", nvda)
	}
	// AI/semis: NVDA direct ($5,000) + 30% look-through of VOO ($1,800).
	if s.AISemis.DirectPct != 32.3 || s.AISemis.TotalPct != 43.9 {
		t.Errorf("AI exposure = %+v", s.AISemis)
	}
	us := find(t, s.Allocation, func(b bucket) bool { return b.Name == "us_equity" })
	if us.Pct != 77.4 {
		t.Errorf("us_equity = %v%%", us.Pct)
	}
	// Tax split over $24,500 of assets: the $10,000 Roth is the only wrapper.
	if s.TaxSplit.TaxAdvantagedPct != 40.8 || s.TaxSplit.Taxable != "$14,500.00" {
		t.Errorf("tax split = %+v", s.TaxSplit)
	}
	gld := find(t, s.Holdings, func(h snapHolding) bool { return h.Ticker == "GLD" })
	if !gld.CollectiblesTax || gld.Gain != "$200.00" {
		t.Errorf("GLD = %+v", gld)
	}

	// Drift: VXUS is 0% of the Roth vs 30% → buy $3,000; US equity is 77.4% vs 60%.
	vx := find(t, s.Drift, func(d drift) bool { return d.Key == "VXUS" })
	if vx.Scope != "Roth IRA" || vx.DriftPts != -30 || vx.ToTarget != "$3,000.00" {
		t.Errorf("VXUS drift = %+v", vx)
	}
	if d := find(t, s.Drift, func(d drift) bool { return d.Key == "us_equity" }); d.DriftPts != 17.4 || d.ToTarget != "-$2,700.00" {
		t.Errorf("us_equity drift = %+v", d)
	}

	if s.Trend.Change != "+$4,000.00" || s.Trend.ChangePct != 20 {
		t.Errorf("trend = %+v", s.Trend)
	}
	if s.Income.MonthlyTotal != "$2,166.66" {
		t.Errorf("income = %+v", s.Income)
	}
	austria := find(t, s.Goals, func(g goalOut) bool { return g.ID == 1 })
	if austria.Current != "$3,000.00" || austria.ProgressPct != 75 || !austria.OnTrack {
		t.Errorf("austria goal = %+v", austria)
	}
	if g := find(t, s.Goals, func(g goalOut) bool { return g.ID == 2 }); g.OnTrack || g.NeededPerMonth == "" {
		t.Errorf("roth goal should be off track: %+v", g)
	}

	for _, f := range []string{"concentration: NVDA", "AI/semiconductor", "idle cash: $2,000.00 uninvested in Roth IRA", "drift: VXUS", "goal off track: Max Roth 2026"} {
		if !hasFlag(s, f) {
			t.Errorf("missing flag %q in %v", f, s.Flags)
		}
	}
	if hasFlag(s, "Vault") {
		t.Errorf("earmarked vaults must never be flagged as idle cash: %v", s.Flags)
	}
	if len(s.Notes) != 1 || !strings.Contains(s.Notes[0], "Old cash") {
		t.Errorf("notes = %v", s.Notes)
	}
}

func TestAccountClassification(t *testing.T) {
	cases := []struct{ kind, sub, name, wantType, wantTax string }{
		{"invested", "roth", "", "retirement", "roth"},
		{"invested", "401k", "", "retirement", "tax_deferred"},
		{"invested", "", "Roth IRA", "retirement", "roth"}, // pre-subtype rows: name fallback
		{"invested", "brokerage", "Individual", "brokerage", "taxable"},
		{"invested", "crypto exchange", "", "crypto", "taxable"},
		{"cash", "hsa", "", "cash", "hsa"},
		{"liability", "credit card", "", "credit", ""},
		{"liability", "student", "", "loan", ""},
	}
	for _, c := range cases {
		typ := accountType(c.kind, c.sub, c.name, "")
		tax := ""
		if typ != "credit" && typ != "loan" {
			tax = taxTreatment(c.sub, c.name, "")
		}
		if typ != c.wantType || tax != c.wantTax {
			t.Errorf("%s/%s/%q = %s/%s, want %s/%s", c.kind, c.sub, c.name, typ, tax, c.wantType, c.wantTax)
		}
	}
	if accountType("invested", "brokerage", "", "retirement") != "retirement" || taxTreatment("brokerage", "", "roth") != "roth" {
		t.Error("owner overrides ignored")
	}
}

func TestEvalExpr(t *testing.T) {
	for in, want := range map[string]string{
		"(7000-2500)/9": "500",
		"0.1+0.2":       "0.3",
		"$1,200 * 0.3":  "360",
		"-5 + 2*3":      "1",
		"10/3":          "3.333333",
	} {
		if got, err := evalExpr(in); err != nil || got != want {
			t.Errorf("%s = %s, %v; want %s", in, got, err, want)
		}
	}
	for _, bad := range []string{"1/0", "os.Exit(1)", "x+1", `"a"+"b"`} {
		if _, err := evalExpr(bad); err == nil {
			t.Errorf("%s should fail", bad)
		}
	}
}

func TestCheckFactRefusesSecrets(t *testing.T) {
	for _, bad := range []string{"SSN is 123-45-6789", "Checking acct 12345678", "card 4111 1111 1111 1111", "password is hunter2", "PIN 1234"} {
		if checkFact("constraint", bad) == nil {
			t.Errorf("stored a secret: %q", bad)
		}
	}
	for _, ok := range []string{"Austria trip on 2027-06-01 costs about $4,000", "Wants $10,000 emergency fund", "Maxes Roth by April 15 2027"} {
		if err := checkFact("goal", ok); err != nil {
			t.Errorf("refused %q: %v", ok, err)
		}
	}
	if checkFact("vibes", "x") == nil {
		t.Error("bad category accepted")
	}
}

// --- MCP endpoint ------------------------------------------------------------------

func testModule(t *testing.T) (*Module, *httptest.Server) {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "adv.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	m := &Module{
		store:  &store{db: database.DB},
		token:  "secret",
		active: map[int64]*turn{},
		deps: Deps{
			Current: func(context.Context) (networth.Current, error) { return fixture(), nil },
			Quote: func(_ context.Context, t string) (networth.Quote, string, error) {
				if t == "VXUS" {
					return networth.Quote{Cents: 7000}, "equity", nil
				}
				return networth.Quote{}, "", errors.New("no price")
			},
		},
	}
	r := chi.NewRouter()
	r.Route("/api", m.MountPublic)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	for _, l := range []label{{Ref: "plaid:austria", Earmarked: true}} {
		if err := m.store.saveLabel(context.Background(), l); err != nil {
			t.Fatal(err)
		}
	}
	return m, srv
}

// call invokes one MCP tool and returns its text result.
func call(t *testing.T, url, tool string, args any) (string, bool) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": args}})
	resp, err := http.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("%s: status %d", tool, resp.StatusCode)
	}
	var out struct {
		Result struct {
			Content []struct{ Text string } `json:"content"`
			IsError bool                    `json:"isError"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out.Result.Content[0].Text, out.Result.IsError
}

func TestMCPGate(t *testing.T) {
	m, srv := testModule(t)
	conv, _ := m.store.createConversation(context.Background(), "chat", "t")
	url := srv.URL + "/api/advisor-mcp/secret/" + itoa(conv)
	post := func(u string, hdr map[string]string) int {
		req, _ := http.NewRequest("POST", u, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := post(url, nil); code != 404 {
		t.Errorf("no turn in flight: got %d, want 404", code)
	}
	m.claim(conv, &turn{conv: conv, send: func(any) {}})
	if code := post(url, nil); code != 200 {
		t.Errorf("live turn: got %d", code)
	}
	if code := post(srv.URL+"/api/advisor-mcp/wrong/"+itoa(conv), nil); code != 404 {
		t.Errorf("wrong token: got %d", code)
	}
	if code := post(url, map[string]string{"CF-Connecting-IP": "1.2.3.4"}); code != 404 {
		t.Errorf("via tunnel: got %d", code)
	}
}

func TestMCPTools(t *testing.T) {
	m, srv := testModule(t)
	ctx := context.Background()
	conv, _ := m.store.createConversation(ctx, "chat", "t")
	tr := &turn{conv: conv, send: func(any) {}}
	m.claim(conv, tr)
	url := srv.URL + "/api/advisor-mcp/secret/" + itoa(conv)

	// tools/list advertises every tool, and nothing that moves money.
	resp, _ := http.Post(url, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	var list struct {
		Result struct{ Tools []struct{ Name string } } `json:"result"`
	}
	json.NewDecoder(resp.Body).Decode(&list)
	resp.Body.Close()
	if len(list.Result.Tools) != 12 {
		t.Errorf("tools = %d, want 12", len(list.Result.Tools))
	}

	text, isErr := call(t, url, "get_snapshot", nil)
	if isErr || !strings.Contains(text, `"netWorth": "$24,000.00"`) || !strings.Contains(text, `"earmarked": true`) {
		t.Errorf("get_snapshot = %.300s", text)
	}
	if text, _ := call(t, url, "get_accounts", nil); !strings.Contains(text, `"deployableCash": "$6,000.00"`) {
		// only the Austria vault is earmarked in this module's labels
		t.Errorf("get_accounts = %.300s", text)
	}
	if text, _ := call(t, url, "get_quote", map[string]any{"ticker": "VXUS"}); !strings.Contains(text, `"price": "$70.00"`) {
		t.Errorf("get_quote = %s", text)
	}
	if text, _ := call(t, url, "calculate", map[string]any{"expression": "(7000-2500)/9"}); !strings.Contains(text, `"result": "500"`) {
		t.Errorf("calculate expression = %s", text)
	}
	// How much VXUS so it's 30% of the $10,000 Roth, priced at $70.
	text, _ = call(t, url, "calculate", map[string]any{"rebalance": map[string]any{"account": "roth", "ticker": "VXUS", "target_pct": 30}})
	for _, want := range []string{`"dollars": "+$3,000.00"`, `"shares": 42.8571`, `"dollars": "+$4,285.71"`, `"uninvestedCashInScope": "$2,000.00"`} {
		if !strings.Contains(text, want) {
			t.Errorf("rebalance missing %s in %s", want, text)
		}
	}

	// Memory: remember → update (supersede) → forget, each pushing a chip.
	text, isErr = call(t, url, "remember_fact", map[string]any{"category": "goal", "content": "Max the Roth every January"})
	if isErr {
		t.Fatalf("remember_fact: %s", text)
	}
	if _, isErr := call(t, url, "remember_fact", map[string]any{"category": "constraint", "content": "acct 123456789"}); !isErr {
		t.Error("account number was stored")
	}
	if _, isErr := call(t, url, "update_fact", map[string]any{"id": 1, "content": "Max the Roth every April"}); isErr {
		t.Error("update_fact failed")
	}
	old, _ := m.store.fact(ctx, 1)
	if old.Active || old.SupersededBy == nil || *old.SupersededBy != 2 || *old.SourceConv != conv {
		t.Errorf("old fact not superseded: %+v", old)
	}
	if text, _ := call(t, url, "search_facts", map[string]any{"query": "roth april"}); !strings.Contains(text, "every April") || strings.Contains(text, "every January") {
		t.Errorf("search_facts = %s", text)
	}
	if _, isErr := call(t, url, "forget_fact", map[string]any{"id": 2}); isErr {
		t.Error("forget_fact failed")
	}
	if active, _ := m.store.facts(ctx, false); len(active) != 0 {
		t.Errorf("active facts after forget = %+v", active)
	}

	var ops []string
	for _, e := range tr.events {
		if e["type"] == "fact" {
			ops = append(ops, e["op"].(string))
		}
	}
	if strings.Join(ops, ",") != "remembered,updated,forgotten" {
		t.Errorf("chips = %v", ops)
	}
	if tr.events[0]["type"] != "snapshot" {
		t.Errorf("get_snapshot didn't record the snapshot for the context drawer")
	}

	// Chip undo: un-forget #2, then undo the update so #1 is active again.
	if err := m.store.undo(ctx, "forgotten", 2); err != nil {
		t.Fatal(err)
	}
	if err := m.store.undo(ctx, "updated", 2); err != nil {
		t.Fatal(err)
	}
	active, _ := m.store.facts(ctx, false)
	if len(active) != 1 || active[0].ID != 1 {
		t.Errorf("after undo, active = %+v", active)
	}
}

func TestMemoryBlockAndSummaries(t *testing.T) {
	m, _ := testModule(t)
	ctx := context.Background()
	old, _ := m.store.createConversation(ctx, "chat", "Roth vs brokerage")
	m.store.addMessage(ctx, old, Message{Role: "user", Content: "should I do the Roth first"})
	id, _ := m.store.addMessage(ctx, old, Message{Role: "assistant", Content: "yes"})
	m.store.addSummary(ctx, old, "Decided to fund the Roth before the taxable brokerage.", id)
	for i := 0; i < 6; i++ { // push the Roth summary out of the 5 most recent
		c, _ := m.store.createConversation(ctx, "chat", "other")
		mid, _ := m.store.addMessage(ctx, c, Message{Role: "user", Content: "hi"})
		m.store.addSummary(ctx, c, "Talked about groceries budget number "+itoa(int64(i)), mid)
	}
	m.store.addFact(ctx, "risk_tolerance", "Comfortable with 100% stocks until 30", 0)

	cur, _ := m.store.createConversation(ctx, "chat", "new")
	c, _ := m.store.conversation(ctx, cur)
	block, err := m.memoryBlock(ctx, c, "How much should go to my Roth this month?", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"### risk_tolerance", "[#1] Comfortable with 100% stocks", "## Recent conversations",
		"groceries budget number 5", "## Older conversations related to this question", "fund the Roth before"} {
		if !strings.Contains(block, want) {
			t.Errorf("memory block missing %q:\n%s", want, block)
		}
	}
	if strings.Contains(block, "groceries budget number 0") {
		t.Error("more than 5 recent summaries injected")
	}

	// A rotated session gets its own conversation's summary plus the unsummarized tail.
	m.store.addMessage(ctx, old, Message{Role: "user", Content: "what about VXUS"})
	c, _ = m.store.conversation(ctx, old)
	block, _ = m.memoryBlock(ctx, c, "next", 0)
	if !strings.Contains(block, "## Earlier in this conversation") || !strings.Contains(block, "Kieran: what about VXUS") {
		t.Errorf("rotated block missing own history:\n%s", block)
	}

	// The idle job picks up conversations with unsummarized messages.
	due, _ := m.store.dueForSummary(ctx, 60, 1) // 1 unsummarized message ≥ 1
	if len(due) != 1 || due[0] != old {
		t.Errorf("due for summary = %v, want [%d]", due, old)
	}
}

// fakeCLI is a stand-in `claude` that refuses Opus with a usage limit (resets
// at 1791396000) and answers on any other model.
const fakeCLI = `#!/bin/sh
cat >/dev/null
case "$*" in
*claude-opus-5-5*)
  echo '{"type":"system","subtype":"init","session_id":"s-opus","model":"claude-opus-5-5","apiKeySource":"none"}'
  echo '{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1791396000,"rateLimitType":"seven_day_opus"}}'
  echo '{"type":"result","subtype":"success","is_error":true,"result":"Claude AI usage limit reached|1791396000"}' ;;
*)
  echo '{"type":"system","subtype":"init","session_id":"s-sonnet","model":"claude-sonnet-5-5","apiKeySource":"none"}'
  echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"Buy VXUS."}}}'
  echo '{"type":"result","subtype":"success","is_error":false,"result":"Buy VXUS."}' ;;
esac
`

func TestOpusLimitFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake CLI is a shell script")
	}
	for _, fallback := range []bool{true, false} {
		m, _ := testModule(t)
		ctx := context.Background()
		m.bin = filepath.Join(t.TempDir(), "claude")
		if err := os.WriteFile(m.bin, []byte(fakeCLI), 0o755); err != nil {
			t.Fatal(err)
		}
		m.sandbox = t.TempDir()
		m.store.saveSettings(ctx, Settings{SonnetFallback: fallback})
		conv, _ := m.store.createConversation(ctx, "chat", "t")
		var sent []map[string]any
		tr := &turn{conv: conv, send: func(v any) {
			if e, ok := v.(map[string]any); ok {
				sent = append(sent, e)
			}
		}}
		m.claim(conv, tr)
		if err := m.runTurn(ctx, tr, conv, "VXUS?"); err != nil {
			t.Fatal(err)
		}
		msgs, _ := m.store.messages(ctx, conv, 0)
		c, _ := m.store.conversation(ctx, conv)
		limit := find(t, sent, func(e map[string]any) bool { return e["type"] == "limit" })
		if limit["resetsAt"] != int64(1791396000) || limit["fallback"] != fallback {
			t.Errorf("fallback=%v: limit event = %v", fallback, limit)
		}
		if !m.opusLimitedUntil().Equal(time.Unix(1791396000, 0)) {
			t.Errorf("fallback=%v: opus reset time not recorded", fallback)
		}
		if fallback {
			if len(msgs) != 2 || msgs[1].Model != "claude-sonnet-5-5" || msgs[1].Content != "Buy VXUS." || c.SessionID != "s-sonnet" {
				t.Errorf("sonnet fallback not used: %+v session=%s", msgs, c.SessionID)
			}
			if !strings.Contains(string(msgs[1].Events), `"type":"limit"`) {
				t.Error("limit chip not saved on the answer")
			}
		} else {
			if len(msgs) != 1 || c.SessionID != "" {
				t.Errorf("no fallback: want only the user message, got %+v", msgs)
			}
			if e := find(t, sent, func(e map[string]any) bool { return e["type"] == "error" }); e["error"] != "usage limit hit" {
				t.Errorf("error event = %v", e)
			}
		}
	}
}
