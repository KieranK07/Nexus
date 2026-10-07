package advisor

import (
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"nexus/internal/integrations/networth"
)

// snapshot.go builds the financial snapshot the advisor reasons over. It is a
// pure function of the live net-worth picture plus the owner's planning inputs
// (account labels, targets, goals, income) and the 90-day snapshot trend, so it
// is rebuilt fresh on every tool call and tested without prices or Plaid.

// label is the owner's annotation for one account (account_labels row).
type label struct {
	Ref          string `json:"ref"`
	Purpose      string `json:"purpose"`
	Earmarked    bool   `json:"earmarked"`
	AccountType  string `json:"accountType"`  // '' = derive
	TaxTreatment string `json:"taxTreatment"` // '' = derive
}

type target struct {
	ID         int64  `json:"id"`
	AccountRef string `json:"accountRef"` // '' = whole invested portfolio
	Key        string `json:"key"`        // ticker or asset class
	TargetBP   int64  `json:"targetBp"`   // basis points, 3000 = 30%
}

type goal struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	TargetCents  int64  `json:"targetCents"`
	TargetDate   string `json:"targetDate"`
	AccountRef   string `json:"accountRef"`
	Priority     int    `json:"priority"`
	CurrentCents *int64 `json:"currentCents"`
	Notes        string `json:"notes"`
	CreatedAt    string `json:"createdAt"`
}

type income struct {
	ID          int64  `json:"id"`
	Source      string `json:"source"`
	AmountCents int64  `json:"amountCents"`
	Frequency   string `json:"frequency"`
	StartDate   string `json:"startDate"`
	EndDate     string `json:"endDate"`
	Notes       string `json:"notes"`
}

type trendPoint struct {
	At         string `json:"at"`
	TotalCents int64  `json:"totalCents"`
}

type snapInput struct {
	Now     time.Time
	Cur     networth.Current
	Labels  map[string]label
	Targets []target
	Goals   []goal
	Income  []income
	Trend   []trendPoint // oldest → newest
}

// --- output ---------------------------------------------------------------

// Snapshot is what get_snapshot returns. Money is pre-formatted ("$1,234.56")
// and percentages are rounded to 0.1 so the model reads numbers, not cents.
type Snapshot struct {
	AsOf           string        `json:"asOf"`
	NetWorth       string        `json:"netWorth"`
	LiquidCash     string        `json:"liquidCash"`
	EarmarkedCash  string        `json:"earmarkedCash"`
	DeployableCash string        `json:"deployableCash"` // liquid cash minus earmarked accounts
	Invested       string        `json:"invested"`
	Liabilities    string        `json:"liabilities"`
	Accounts       []snapAccount `json:"accounts"`
	Holdings       []snapHolding `json:"holdings"`
	Allocation     []bucket      `json:"allocationByAssetClass"` // % of invested
	Sectors        []bucket      `json:"sectorConcentration"`    // % of invested
	SingleStocks   []bucket      `json:"singleStockConcentration"`
	AISemis        aiExposure    `json:"aiSemiconductorExposure"`
	TaxSplit       taxSplit      `json:"taxAdvantagedVsTaxable"`
	Drift          []drift       `json:"driftVsTargets"`
	Trend          trendOut      `json:"netWorthTrend90d"`
	CreditCards    []snapAccount `json:"creditCards"`
	Income         incomeOut     `json:"income"`
	Goals          []goalOut     `json:"goals"`
	Flags          []string      `json:"flags"` // computed warnings worth raising
	Unclassified   []string      `json:"unclassifiedTickers,omitempty"`
	Notes          []string      `json:"notes,omitempty"`
}

type snapAccount struct {
	Ref            string `json:"ref"`
	Institution    string `json:"institution,omitempty"`
	Name           string `json:"name"`
	Type           string `json:"type"`         // cash | brokerage | retirement | crypto | credit | loan
	TaxTreatment   string `json:"taxTreatment"` // taxable | roth | tax_deferred | hsa | 529
	Balance        string `json:"balance"`
	Purpose        string `json:"purpose,omitempty"`
	Earmarked      bool   `json:"earmarked,omitempty"` // short-term money: never invest it
	UninvestedCash string `json:"uninvestedCash,omitempty"`

	balanceCents int64
	cashCents    int64 // uninvested cash inside an investment account
}

type snapHolding struct {
	Ticker          string  `json:"ticker"`
	Name            string  `json:"name,omitempty"`
	Shares          string  `json:"shares"`
	Price           string  `json:"price"`
	Value           string  `json:"value"`
	CostBasis       string  `json:"costBasis,omitempty"`
	Gain            string  `json:"unrealizedGain,omitempty"`
	Account         string  `json:"account"`
	AccountRef      string  `json:"accountRef"`
	AssetClass      string  `json:"assetClass"`
	Sector          string  `json:"sector"`
	PctNetWorth     float64 `json:"pctOfNetWorth"`
	PctInvested     float64 `json:"pctOfInvested"`
	CollectiblesTax bool    `json:"collectiblesTax,omitempty"` // gold/silver ETFs: 28% max LTCG

	valueCents int64
	priceCents int64
	info       tickerInfo
}

type bucket struct {
	Name  string  `json:"name"`
	Value string  `json:"value"`
	Pct   float64 `json:"pct"`
	PctNW float64 `json:"pctOfNetWorth,omitempty"`
}

type aiExposure struct {
	Direct      string  `json:"direct"`    // AI/semiconductor single stocks + thematic funds
	DirectPct   float64 `json:"directPct"` // % of invested
	LookThrough string  `json:"lookThroughEstimate"`
	TotalPct    float64 `json:"totalPctEstimate"` // direct + estimated share inside broad funds
	Note        string  `json:"note"`
}

type taxSplit struct {
	TaxAdvantaged    string   `json:"taxAdvantaged"`
	TaxAdvantagedPct float64  `json:"taxAdvantagedPct"`
	Taxable          string   `json:"taxable"`
	TaxablePct       float64  `json:"taxablePct"`
	ByTreatment      []bucket `json:"byTreatment"`
}

type drift struct {
	Scope      string  `json:"scope"` // account name or "portfolio"
	AccountRef string  `json:"accountRef"`
	Key        string  `json:"key"`
	CurrentPct float64 `json:"currentPct"`
	TargetPct  float64 `json:"targetPct"`
	DriftPts   float64 `json:"driftPts"`
	ToTarget   string  `json:"dollarsToTarget"` // positive = buy, negative = sell/trim
}

type trendOut struct {
	Start     string       `json:"start,omitempty"`
	StartAt   string       `json:"startAt,omitempty"`
	Now       string       `json:"now"`
	Change    string       `json:"change,omitempty"`
	ChangePct float64      `json:"changePct,omitempty"`
	Points    []trendPoint `json:"points,omitempty"` // ≤14, oldest → newest
}

type incomeOut struct {
	MonthlyTotal string     `json:"monthlyTotal"`
	AnnualTotal  string     `json:"annualTotal"`
	Sources      []incomeIt `json:"sources"`
}

type incomeIt struct {
	ID        int64  `json:"id"`
	Source    string `json:"source"`
	Amount    string `json:"amount"`
	Frequency string `json:"frequency"`
	Monthly   string `json:"monthlyEquivalent,omitempty"`
	Active    bool   `json:"active"`
	StartDate string `json:"startDate,omitempty"`
	EndDate   string `json:"endDate,omitempty"`
	Notes     string `json:"notes,omitempty"`
}

type goalOut struct {
	ID             int64   `json:"id"`
	Name           string  `json:"name"`
	Target         string  `json:"target"`
	Current        string  `json:"current"`
	ProgressPct    float64 `json:"progressPct"`
	TargetDate     string  `json:"targetDate,omitempty"`
	MonthsLeft     float64 `json:"monthsLeft,omitempty"`
	NeededPerMonth string  `json:"neededPerMonth,omitempty"`
	Account        string  `json:"linkedAccount,omitempty"`
	Priority       int     `json:"priority"`
	OnTrack        bool    `json:"onTrack"`
	Notes          string  `json:"notes,omitempty"`
}

// --- builder --------------------------------------------------------------

const (
	concentrationFlagBP = 1000 // a single stock ≥ 10% of invested
	aiFlagBP            = 3000 // AI/semis (with look-through) ≥ 30% of invested
	driftFlagPts        = 5.0  // a target off by ≥ 5 percentage points
	idleCashFlagCents   = 10000
)

func buildSnapshot(in snapInput) Snapshot {
	cur := in.Cur
	s := Snapshot{
		AsOf:        in.Now.UTC().Format(time.RFC3339),
		NetWorth:    usd(cur.Totals.TotalCents),
		Invested:    usd(cur.Totals.InvestedCents),
		Liabilities: usd(cur.Totals.LiabilitiesCents),
	}
	accts, holdings := collect(in)

	// Cash, earmarks, credit cards, tax split.
	var liquid, earmarked, advantaged, taxable int64
	byTax := map[string]int64{}
	for i := range accts {
		a := &accts[i]
		switch a.Type {
		case "credit", "loan":
			if a.Type == "credit" {
				s.CreditCards = append(s.CreditCards, *a)
			}
			continue
		case "cash":
			liquid += a.balanceCents
			if a.Earmarked {
				earmarked += a.balanceCents
			}
		}
		byTax[a.TaxTreatment] += a.balanceCents
		if a.TaxTreatment == "taxable" {
			taxable += a.balanceCents
		} else {
			advantaged += a.balanceCents
		}
		if a.cashCents >= idleCashFlagCents && !a.Earmarked {
			s.Flags = append(s.Flags, "idle cash: "+usd(a.cashCents)+" uninvested in "+a.Name)
		}
	}
	s.Accounts = accts
	s.LiquidCash, s.EarmarkedCash = usd(liquid), usd(earmarked)
	s.DeployableCash = usd(liquid - earmarked)
	assets := advantaged + taxable
	s.TaxSplit = taxSplit{
		TaxAdvantaged: usd(advantaged), TaxAdvantagedPct: pct(advantaged, assets),
		Taxable: usd(taxable), TaxablePct: pct(taxable, assets),
		ByTreatment: buckets(byTax, assets, 0),
	}

	// Holdings: shares of invested and net worth, allocation, sectors, singles, AI.
	var invested int64
	for _, h := range holdings {
		invested += h.valueCents
	}
	byClass, bySector, singles := map[string]int64{}, map[string]int64{}, map[string]int64{}
	var aiDirect, aiLook float64
	unclassified := map[string]bool{}
	for i := range holdings {
		h := &holdings[i]
		h.PctInvested = pct(h.valueCents, invested)
		h.PctNetWorth = pct(h.valueCents, cur.Totals.TotalCents)
		byClass[h.AssetClass] += h.valueCents
		bySector[h.Sector] += h.valueCents
		if !h.info.fund && h.AssetClass != "crypto" && h.AssetClass != "cash" {
			singles[h.Ticker] += h.valueCents
		}
		if h.info.ai >= 1 {
			aiDirect += float64(h.valueCents)
		} else {
			aiLook += float64(h.valueCents) * h.info.ai
		}
		if h.Sector == "unclassified" {
			unclassified[h.Ticker] = true
		}
	}
	s.Holdings = holdings
	s.Allocation = buckets(byClass, invested, 0)
	s.Sectors = buckets(bySector, invested, 0)
	s.SingleStocks = buckets(singles, invested, cur.Totals.TotalCents)
	for _, b := range s.SingleStocks {
		if b.Pct*100 >= concentrationFlagBP {
			s.Flags = append(s.Flags, "concentration: "+b.Name+" is "+fmtPct(b.Pct)+" of invested assets")
		}
	}
	direct, look := int64(math.Round(aiDirect)), int64(math.Round(aiLook))
	s.AISemis = aiExposure{
		Direct: usd(direct), DirectPct: pct(direct, invested),
		LookThrough: usd(look), TotalPct: pct(direct+look, invested),
		Note: "direct = AI/semiconductor stocks and thematic funds; look-through is a rough estimate of AI/semis weight inside broad index funds (e.g. ~30% of an S&P 500 fund)",
	}
	if s.AISemis.TotalPct*100 >= aiFlagBP {
		s.Flags = append(s.Flags, "AI/semiconductor exposure ≈ "+fmtPct(s.AISemis.TotalPct)+" of invested assets (incl. look-through)")
	}
	for t := range unclassified {
		s.Unclassified = append(s.Unclassified, t)
	}
	sort.Strings(s.Unclassified)

	s.Drift = computeDrift(in.Targets, accts, holdings)
	for _, d := range s.Drift {
		if math.Abs(d.DriftPts) >= driftFlagPts {
			s.Flags = append(s.Flags, "drift: "+d.Key+" in "+d.Scope+" is "+fmtPct(d.CurrentPct)+" vs target "+fmtPct(d.TargetPct))
		}
	}

	s.Trend = computeTrend(in.Trend, cur.Totals.TotalCents)
	s.Income = computeIncome(in.Income, in.Now)
	s.Goals = computeGoals(in.Goals, accts, in.Now)
	for _, g := range s.Goals {
		if !g.OnTrack {
			s.Flags = append(s.Flags, "goal off track: "+g.Name+" ("+fmtPct(g.ProgressPct)+" funded)")
		}
	}
	if !cur.BalancesCounted && len(cur.Balances) > 0 {
		names := make([]string, 0, len(cur.Balances))
		for _, b := range cur.Balances {
			names = append(names, b.Label)
		}
		s.Notes = append(s.Notes, "manual balances not counted (Plaid is linked and is the source of truth for cash/debt): "+strings.Join(names, ", "))
	}
	if s.Flags == nil {
		s.Flags = []string{}
	}
	return s
}

// collect flattens Plaid accounts, manual balances, and manual holdings into
// one account list with classified positions. Manual holdings are grouped into
// pseudo-accounts by their label.
func collect(in snapInput) ([]snapAccount, []snapHolding) {
	var accts []snapAccount
	var holdings []snapHolding
	add := func(a snapAccount, kind, subtype string, pos []snapHolding) {
		l := in.Labels[a.Ref]
		a.Type = accountType(kind, subtype, a.Name, l.AccountType)
		if a.Type != "credit" && a.Type != "loan" {
			a.TaxTreatment = taxTreatment(subtype, a.Name, l.TaxTreatment)
		}
		a.Purpose, a.Earmarked = l.Purpose, l.Earmarked
		a.Balance = usd(a.balanceCents)
		var held int64
		for i := range pos {
			pos[i].Account, pos[i].AccountRef = a.Name, a.Ref
			held += pos[i].valueCents
		}
		// Investment accounts: whatever the positions don't cover is cash; an
		// account Plaid gave no positions for is one opaque position, so the
		// allocation still adds up to the invested total.
		if a.Type == "brokerage" || a.Type == "retirement" || a.Type == "crypto" {
			switch {
			case len(pos) == 0 && a.balanceCents != 0:
				class := "unclassified"
				if a.Type == "crypto" {
					class = "crypto"
				}
				pos = append(pos, synthetic(a, "(positions unknown)", class, a.balanceCents))
			case a.balanceCents > held:
				a.cashCents = a.balanceCents - held
				a.UninvestedCash = usd(a.cashCents)
				pos = append(pos, synthetic(a, "CASH", "cash", a.cashCents))
			}
		}
		accts = append(accts, a)
		holdings = append(holdings, pos...)
	}

	for _, pa := range in.Cur.Accounts {
		var pos []snapHolding
		for _, ph := range pa.Holdings {
			h := classify(ph.Ticker)
			h.Name, h.Shares = ph.Name, ph.Qty
			h.priceCents, h.valueCents = ph.PriceCents, ph.ValueCents
			h.Price, h.Value = usd(ph.PriceCents), usd(ph.ValueCents)
			if ph.CostBasisCents != nil {
				h.CostBasis = usd(*ph.CostBasisCents)
				h.Gain = usd(ph.ValueCents - *ph.CostBasisCents)
			}
			pos = append(pos, h)
		}
		add(snapAccount{Ref: "plaid:" + pa.ID, Institution: pa.Institution, Name: pa.Name, balanceCents: pa.BalanceCents},
			pa.Kind, pa.Subtype, pos)
	}

	if in.Cur.BalancesCounted {
		for _, b := range in.Cur.Balances {
			kind := "cash"
			if b.Kind == "liability" {
				kind = "liability"
			}
			add(snapAccount{Ref: "manual:" + itoa(b.ID), Name: b.Label, balanceCents: b.AmountCents}, kind, "", nil)
		}
	}

	// Manual holdings, grouped by label into pseudo-accounts.
	groups := map[string][]networth.HoldingValue{}
	var order []string
	for _, hv := range in.Cur.Holdings {
		if _, ok := groups[hv.Label]; !ok {
			order = append(order, hv.Label)
		}
		groups[hv.Label] = append(groups[hv.Label], hv)
	}
	for _, lbl := range order {
		var pos []snapHolding
		var total int64
		allCrypto := true
		for _, hv := range groups[lbl] {
			h := classify(hv.Ticker)
			if hv.Type == "crypto" {
				h = snapHolding{Ticker: hv.Ticker, info: tickerInfo{class: "crypto", sector: "crypto", fund: true}}
				h.AssetClass, h.Sector = "crypto", "crypto"
			} else {
				allCrypto = false
			}
			h.Shares, h.Price, h.Value = hv.Qty, hv.Price, hv.Value
			h.priceCents, h.valueCents = hv.PriceCents, hv.ValueCents
			total += hv.ValueCents
			pos = append(pos, h)
		}
		name, kind := lbl, "invested"
		if name == "" {
			name = "Manual holdings"
		}
		if allCrypto {
			kind = "crypto"
		}
		add(snapAccount{Ref: "holdings:" + lbl, Name: name, balanceCents: total}, kind, "", pos)
	}
	return accts, holdings
}

// retirementSubtypes are Plaid investment subtypes held in a retirement wrapper.
var retirementSubtypes = map[string]string{
	"roth": "roth", "roth 401k": "roth",
	"ira": "tax_deferred", "401k": "tax_deferred", "403b": "tax_deferred", "457b": "tax_deferred",
	"sep ira": "tax_deferred", "simple ira": "tax_deferred", "pension": "tax_deferred",
	"keogh": "tax_deferred", "retirement": "tax_deferred", "thrift savings plan": "tax_deferred",
	"hsa": "hsa", "529": "529",
}

func accountType(kind, subtype, name, override string) string {
	if override != "" {
		return override
	}
	sub := strings.ToLower(subtype)
	switch kind {
	case "liability":
		if sub == "" || strings.Contains(sub, "credit") || sub == "paypal" {
			return "credit"
		}
		return "loan"
	case "crypto":
		return "crypto"
	case "invested":
		if sub == "crypto exchange" {
			return "crypto"
		}
		if retirementSubtypes[sub] != "" || nameTax(name) != "" {
			return "retirement" // incl. HSA/529: tax-advantaged wrappers
		}
		return "brokerage"
	}
	return "cash"
}

func taxTreatment(subtype, name, override string) string {
	if override != "" {
		return override
	}
	if t := retirementSubtypes[strings.ToLower(subtype)]; t != "" {
		return t
	}
	if t := nameTax(name); t != "" {
		return t
	}
	return "taxable"
}

// nameTax is the fallback when Plaid gave no subtype (manual accounts, rows
// synced before subtype was stored): the account name usually says "Roth IRA".
func nameTax(name string) string {
	n := " " + strings.ToLower(name) + " "
	switch {
	case strings.Contains(n, "roth"):
		return "roth"
	case strings.Contains(n, " ira ") || strings.Contains(n, "401(k)") || strings.Contains(n, "401k") || strings.Contains(n, "403b"):
		return "tax_deferred"
	case strings.Contains(n, " hsa "):
		return "hsa"
	}
	return ""
}

func computeDrift(targets []target, accts []snapAccount, holdings []snapHolding) []drift {
	out := []drift{}
	names := map[string]string{}
	for _, a := range accts {
		names[a.Ref] = a.Name
	}
	for _, t := range targets {
		scope := "portfolio"
		if t.AccountRef != "" {
			scope = names[t.AccountRef]
			if scope == "" {
				continue // account no longer exists
			}
		}
		var total, cur int64
		for _, h := range holdings {
			if t.AccountRef != "" && h.AccountRef != t.AccountRef {
				continue
			}
			total += h.valueCents
			if strings.EqualFold(h.Ticker, t.Key) || h.AssetClass == strings.ToLower(t.Key) {
				cur += h.valueCents
			}
		}
		want := total * t.TargetBP / 10000
		curPct, tgtPct := pct(cur, total), round1(float64(t.TargetBP)/100)
		out = append(out, drift{
			Scope: scope, AccountRef: t.AccountRef, Key: t.Key, CurrentPct: curPct, TargetPct: tgtPct,
			DriftPts: round1(curPct - tgtPct), ToTarget: usd(want - cur),
		})
	}
	return out
}

func computeTrend(pts []trendPoint, nowCents int64) trendOut {
	out := trendOut{Now: usd(nowCents)}
	if len(pts) == 0 {
		return out
	}
	first := pts[0]
	out.Start, out.StartAt = usd(first.TotalCents), first.At
	out.Change = signedUSD(nowCents - first.TotalCents)
	out.ChangePct = pct(nowCents-first.TotalCents, abs(first.TotalCents))
	step := (len(pts) + 13) / 14 // ≤14 points keeps the payload small
	for i := 0; i < len(pts); i += step {
		out.Points = append(out.Points, pts[i])
	}
	return out
}

// perMonth converts an amount to a monthly equivalent (12 months/year).
var perMonth = map[string]func(int64) int64{
	"weekly":      func(c int64) int64 { return c * 52 / 12 },
	"biweekly":    func(c int64) int64 { return c * 26 / 12 },
	"semimonthly": func(c int64) int64 { return c * 2 },
	"monthly":     func(c int64) int64 { return c },
	"yearly":      func(c int64) int64 { return c / 12 },
}

func computeIncome(items []income, now time.Time) incomeOut {
	today := now.Format("2006-01-02")
	var monthly int64
	out := incomeOut{Sources: []incomeIt{}}
	for _, it := range items {
		active := (it.StartDate == "" || it.StartDate <= today) && (it.EndDate == "" || it.EndDate >= today)
		o := incomeIt{ID: it.ID, Source: it.Source, Amount: usd(it.AmountCents), Frequency: it.Frequency,
			Active: active, StartDate: it.StartDate, EndDate: it.EndDate, Notes: it.Notes}
		if f, ok := perMonth[it.Frequency]; ok {
			m := f(it.AmountCents)
			o.Monthly = usd(m)
			if active {
				monthly += m
			}
		}
		out.Sources = append(out.Sources, o)
	}
	out.MonthlyTotal, out.AnnualTotal = usd(monthly), usd(monthly*12)
	return out
}

func computeGoals(goals []goal, accts []snapAccount, now time.Time) []goalOut {
	out := []goalOut{}
	byRef := map[string]snapAccount{}
	for _, a := range accts {
		byRef[a.Ref] = a
	}
	for _, g := range goals {
		var cur int64
		o := goalOut{ID: g.ID, Name: g.Name, Target: usd(g.TargetCents), TargetDate: g.TargetDate,
			Priority: g.Priority, Notes: g.Notes, OnTrack: true}
		if a, ok := byRef[g.AccountRef]; ok {
			o.Account, cur = a.Name, a.balanceCents
		}
		if g.CurrentCents != nil {
			cur = *g.CurrentCents
		}
		o.Current, o.ProgressPct = usd(cur), pct(cur, g.TargetCents)
		if cur >= g.TargetCents {
			out = append(out, o)
			continue
		}
		due, err := time.Parse("2006-01-02", g.TargetDate)
		if err != nil {
			out = append(out, o)
			continue
		}
		months := due.Sub(now).Hours() / 24 / 30.44
		o.MonthsLeft = round1(math.Max(months, 0))
		if months <= 0 {
			o.OnTrack = false // overdue and unfunded
		} else {
			o.NeededPerMonth = usd(int64(math.Ceil(float64(g.TargetCents-cur) / math.Max(months, 1))))
			// Behind a straight-line schedule from when the goal was set, by more
			// than 10 points, counts as off track.
			if start, err := time.Parse(time.RFC3339, g.CreatedAt); err == nil && due.After(start) {
				elapsed := now.Sub(start).Hours() / due.Sub(start).Hours() * 100
				o.OnTrack = o.ProgressPct >= elapsed-10
			}
		}
		out = append(out, o)
	}
	return out
}

// --- small helpers ---------------------------------------------------------

func buckets(m map[string]int64, total, nw int64) []bucket {
	out := make([]bucket, 0, len(m))
	for k, v := range m {
		b := bucket{Name: k, Value: usd(v), Pct: pct(v, total)}
		if nw != 0 {
			b.PctNW = pct(v, nw)
		}
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Pct != out[j].Pct {
			return out[i].Pct > out[j].Pct
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func pct(part, whole int64) float64 {
	if whole == 0 {
		return 0
	}
	return round1(float64(part) / float64(whole) * 100)
}

func round1(f float64) float64 { return math.Round(f*10) / 10 }

func fmtPct(f float64) string { return trimFloat(f) + "%" }

func usd(c int64) string { return networth.FormatMoney(c) }

func signedUSD(c int64) string {
	if c >= 0 {
		return "+" + usd(c)
	}
	return usd(c)
}

func abs(c int64) int64 {
	if c < 0 {
		return -c
	}
	return c
}

// synthetic is a non-security position (uninvested cash, or an account whose
// positions Plaid didn't report).
func synthetic(a snapAccount, ticker, class string, cents int64) snapHolding {
	return snapHolding{Ticker: ticker, Shares: "-", Price: "-", Value: usd(cents),
		Account: a.Name, AccountRef: a.Ref, AssetClass: class, Sector: class, valueCents: cents,
		info: tickerInfo{class: class, sector: class, fund: true}}
}

// --- ticker classification -------------------------------------------------

// tickerInfo classifies a security. ai is the rough share of the position in
// AI/semiconductor names: 1 for the stocks and thematic funds themselves, a
// look-through estimate for broad funds, 0 otherwise.
type tickerInfo struct {
	class  string // us_equity | intl_equity | global_equity | bonds | precious_metals | crypto | real_estate | cash
	sector string // broad_market | growth_tech | semiconductors | ai_software | international | bonds | ...
	fund   bool   // fund/ETF (diversified) vs a single stock
	ai     float64
}

// ponytail: a static table of the tickers a US retail portfolio usually holds,
// with look-through AI weights estimated from index composition (2025-26).
// Anything missing lands in "unclassified" and is listed in the snapshot so the
// model can look it up. Upgrade path: Finnhub /stock/profile2 + ETF holdings.
var tickers = func() map[string]tickerInfo {
	m := map[string]tickerInfo{}
	set := func(info tickerInfo, syms ...string) {
		for _, s := range syms {
			m[s] = info
		}
	}
	set(tickerInfo{"us_equity", "broad_market", true, 0.30},
		"VOO", "SPY", "IVV", "SPLG", "VTI", "ITOT", "SCHB", "SCHX", "FXAIX", "FSKAX", "FZROX", "FNILX",
		"SWPPX", "SWTSX", "VFIAX", "VTSAX", "VV", "IWB", "SCHK")
	set(tickerInfo{"us_equity", "broad_market", true, 0.10},
		"RSP", "VO", "IJH", "VTV", "SCHV", "IWD", "VIG", "DIA", "MDY")
	set(tickerInfo{"us_equity", "dividend", true, 0.05}, "SCHD", "VYM", "DGRO", "HDV", "NOBL")
	set(tickerInfo{"us_equity", "small_cap", true, 0.05}, "IWM", "VB", "IJR", "SCHA", "VBR", "AVUV")
	set(tickerInfo{"us_equity", "growth_tech", true, 0.55}, "QQQ", "QQQM", "VUG", "SCHG", "IWF", "MGK", "SPYG")
	set(tickerInfo{"us_equity", "growth_tech", true, 0.70}, "VGT", "XLK", "FTEC", "IYW")
	set(tickerInfo{"us_equity", "semiconductors", true, 1}, "SMH", "SOXX", "SOXQ", "SOXL", "PSI", "XSD", "FTXL")
	set(tickerInfo{"us_equity", "ai_software", true, 1}, "AIQ", "BOTZ", "CHAT", "THNQ", "IGPT", "ARTY")
	set(tickerInfo{"us_equity", "software", true, 0.40}, "IGV", "ARKK", "WCLD")
	set(tickerInfo{"intl_equity", "international", true, 0.08},
		"VXUS", "VEA", "VWO", "IXUS", "IEFA", "IEMG", "SCHF", "SCHE", "SPDW", "SPEM", "VEU", "EFA", "EEM",
		"FTIHX", "FZILX", "FSPSX", "VTIAX", "AVDV")
	set(tickerInfo{"global_equity", "broad_market", true, 0.22}, "VT", "ACWI", "VTWAX")
	set(tickerInfo{"bonds", "bonds", true, 0},
		"BND", "AGG", "BNDX", "VGIT", "VGSH", "VGLT", "SCHZ", "TLT", "IEF", "SHY", "VTEB", "MUB", "FXNAX",
		"BSV", "BIV", "VCIT", "LQD", "HYG", "TIP", "SCHP", "VTIP", "IUSB", "FBND", "SCHR", "SPAB")
	set(tickerInfo{"cash", "cash", true, 0},
		"SGOV", "BIL", "SHV", "USFR", "TFLO", "SPAXX", "FDRXX", "FZFXX", "VMFXX", "SWVXX", "VUSXX", "CUR:USD")
	set(tickerInfo{"precious_metals", "precious_metals", true, 0},
		"GLD", "IAU", "GLDM", "SGOL", "AAAU", "BAR", "OUNZ", "IAUM", "SLV", "SIVR")
	set(tickerInfo{"crypto", "crypto", true, 0}, "IBIT", "FBTC", "BITB", "ARKB", "GBTC", "ETHA", "ETHE", "FETH", "BITO")
	set(tickerInfo{"real_estate", "real_estate", true, 0}, "VNQ", "SCHH", "XLRE", "USRT")
	set(tickerInfo{"us_equity", "semiconductors", false, 1},
		"NVDA", "AMD", "AVGO", "TSM", "INTC", "QCOM", "MU", "ASML", "ARM", "MRVL", "TXN", "AMAT", "LRCX",
		"KLAC", "ADI", "ON", "MCHP", "NXPI", "SMCI")
	set(tickerInfo{"us_equity", "ai_software", false, 1},
		"MSFT", "GOOGL", "GOOG", "META", "AMZN", "ORCL", "PLTR", "AI", "SNOW", "CRWV", "NBIS")
	set(tickerInfo{"us_equity", "tech", false, 0}, "AAPL", "CRM", "ADBE", "NOW", "SHOP", "NFLX", "UBER", "IBM", "CSCO")
	set(tickerInfo{"us_equity", "consumer", false, 0}, "TSLA", "COST", "WMT", "HD", "NKE", "MCD", "SBUX", "DIS", "KO", "PEP")
	set(tickerInfo{"us_equity", "financials", false, 0}, "BRK.B", "BRK-B", "JPM", "V", "MA", "BAC", "GS", "HOOD", "COIN", "SOFI")
	set(tickerInfo{"us_equity", "healthcare", false, 0}, "UNH", "JNJ", "LLY", "PFE", "ABBV", "MRK", "NVO")
	set(tickerInfo{"us_equity", "energy", false, 0}, "XOM", "CVX")
	return m
}()

// classify returns a holding pre-filled with its asset class and sector. An
// unknown 5-letter ticker ending in X is a mutual fund; any other unknown is
// treated as a single stock.
func classify(ticker string) snapHolding {
	t := strings.ToUpper(strings.TrimSpace(ticker))
	info, ok := tickers[t]
	if !ok {
		info = tickerInfo{class: "us_equity", sector: "unclassified"}
		if len(t) == 5 && strings.HasSuffix(t, "X") {
			info.fund = true
		}
	}
	return snapHolding{Ticker: t, AssetClass: info.class, Sector: info.sector, info: info,
		CollectiblesTax: info.class == "precious_metals"}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// trimFloat renders 12.0 as "12" and 12.5 as "12.5".
func trimFloat(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }
