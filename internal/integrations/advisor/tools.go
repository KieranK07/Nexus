package advisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"math"
	"strconv"
	"strings"
	"time"

	"nexus/internal/mcp"
)

// tools.go is the advisor's MCP tool set: the model's only window onto the
// owner's data. Read tools build a fresh snapshot per call; memory tools write
// advisor_facts and push a chip to the conversation's live turn. Nothing here
// moves money, places trades, or touches the filesystem.

func obj(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func prop(typ, desc string) map[string]any { return map[string]any{"type": typ, "description": desc} }

// tools returns the tool set bound to one conversation (fact attribution and
// chips route by conv).
func (m *Module) tools(conv int64) []mcp.Tool {
	snapshot := func(ctx context.Context) (Snapshot, error) { return m.snapshot(ctx) }
	return []mcp.Tool{
		{
			Name:        "get_snapshot",
			Description: "Full current financial snapshot: every account (type, tax treatment, balance, purpose, earmarked flag), every holding (shares, price, value, cost basis, % of net worth), net worth, liquid/deployable/earmarked cash, allocation by asset class, sector and single-stock concentration, AI/semiconductor exposure, tax-advantaged vs taxable split, drift vs targets, 90-day trend, credit cards, income, goals, and pre-computed flags. Call this first in every conversation, before giving any numbers.",
			Schema:      obj(map[string]any{}),
			Call: func(ctx context.Context, _ json.RawMessage) (any, error) {
				s, err := snapshot(ctx)
				if err == nil {
					m.notify(conv, map[string]any{"type": "snapshot", "data": s})
				}
				return s, err
			},
		},
		{
			Name:        "get_accounts",
			Description: "Every account with institution, type (cash/brokerage/retirement/crypto/credit/loan), tax treatment, balance, purpose label and earmarked flag. Earmarked accounts are short-term money: never suggest investing them.",
			Schema:      obj(map[string]any{}),
			Call: func(ctx context.Context, _ json.RawMessage) (any, error) {
				s, err := snapshot(ctx)
				return map[string]any{"accounts": s.Accounts, "liquidCash": s.LiquidCash, "earmarkedCash": s.EarmarkedCash, "deployableCash": s.DeployableCash}, err
			},
		},
		{
			Name:        "get_holdings",
			Description: "Every position with ticker, shares, price, value, cost basis and unrealized gain when known, account, asset class, sector, and % of net worth and of invested assets; plus allocation and concentration rollups.",
			Schema:      obj(map[string]any{}),
			Call: func(ctx context.Context, _ json.RawMessage) (any, error) {
				s, err := snapshot(ctx)
				return map[string]any{"holdings": s.Holdings, "allocationByAssetClass": s.Allocation,
					"singleStockConcentration": s.SingleStocks, "aiSemiconductorExposure": s.AISemis,
					"unclassifiedTickers": s.Unclassified}, err
			},
		},
		{
			Name:        "get_net_worth_history",
			Description: "Net worth snapshots over the last N days (default 90, max 1825), oldest first, plus the change to today's live total.",
			Schema:      obj(map[string]any{"days": prop("integer", "lookback in days")}),
			Call: func(ctx context.Context, args json.RawMessage) (any, error) {
				var a struct{ Days int }
				_ = json.Unmarshal(args, &a)
				if a.Days <= 0 {
					a.Days = 90
				}
				a.Days = min(a.Days, 1825)
				pts, err := m.store.trend(ctx, a.Days)
				if err != nil {
					return nil, err
				}
				cur, err := m.deps.Current(ctx)
				if err != nil {
					return nil, err
				}
				return computeTrend(pts, cur.Totals.TotalCents), nil
			},
		},
		{
			Name:        "get_income",
			Description: "Income sources with amount, frequency, monthly equivalent, active dates, and monthly/annual totals.",
			Schema:      obj(map[string]any{}),
			Call: func(ctx context.Context, _ json.RawMessage) (any, error) {
				s, err := snapshot(ctx)
				return s.Income, err
			},
		},
		{
			Name:        "get_goals",
			Description: "Savings goals with target, current amount, progress, target date, months left, needed per month, linked account, priority, and whether each is on track.",
			Schema:      obj(map[string]any{}),
			Call: func(ctx context.Context, _ json.RawMessage) (any, error) {
				s, err := snapshot(ctx)
				return s.Goals, err
			},
		},
		{
			Name:        "get_quote",
			Description: "Live price for a ticker (stocks/ETFs) or crypto symbol (BTC, ETH, ...).",
			Schema:      obj(map[string]any{"ticker": prop("string", "e.g. VXUS or BTC")}, "ticker"),
			Call: func(ctx context.Context, args json.RawMessage) (any, error) {
				var a struct{ Ticker string }
				if err := json.Unmarshal(args, &a); err != nil || strings.TrimSpace(a.Ticker) == "" {
					return nil, errors.New("ticker is required")
				}
				q, kind, err := m.deps.Quote(ctx, a.Ticker)
				if err != nil {
					return nil, err
				}
				out := map[string]any{"ticker": strings.ToUpper(a.Ticker), "kind": kind, "price": usd(q.Cents)}
				if q.OpenCents > 0 {
					out["dayChangePct"] = pct(q.Cents-q.OpenCents, q.OpenCents)
				}
				return out, nil
			},
		},
		{
			Name: "calculate",
			Description: "Exact math, server side. Pass `expression` for arithmetic (+ - * / and parentheses, e.g. \"(7000-2500)/9\"), " +
				"or `rebalance` to size a trade from live holdings: {account, ticker, target_pct, contribution?}. " +
				"Example: how much VXUS to buy so it is 30% of the Roth → rebalance {account: \"Roth\", ticker: \"VXUS\", target_pct: 30}. " +
				"Use this instead of doing arithmetic in your head.",
			Schema: obj(map[string]any{
				"expression": prop("string", "arithmetic expression"),
				"rebalance": obj(map[string]any{
					"account":      prop("string", "account name or ref; omit for the whole portfolio"),
					"ticker":       prop("string", "ticker to size"),
					"target_pct":   prop("number", "target % of the account (0-100)"),
					"contribution": prop("number", "optional new cash, in dollars, going into the account first"),
				}, "ticker", "target_pct"),
			}),
			Call: func(ctx context.Context, args json.RawMessage) (any, error) {
				var a struct {
					Expression string        `json:"expression"`
					Rebalance  *rebalanceReq `json:"rebalance"`
				}
				if err := json.Unmarshal(args, &a); err != nil {
					return nil, err
				}
				if a.Rebalance != nil {
					s, err := snapshot(ctx)
					if err != nil {
						return nil, err
					}
					return m.rebalance(ctx, s, *a.Rebalance)
				}
				if a.Expression == "" {
					return nil, errors.New("pass expression or rebalance")
				}
				v, err := evalExpr(a.Expression)
				if err != nil {
					return nil, err
				}
				return map[string]any{"expression": a.Expression, "result": v}, nil
			},
		},
		{
			Name:        "remember_fact",
			Description: "Save a durable fact or decision to long-term memory (survives across conversations). Categories: " + strings.Join(categories, ", ") + ". One fact per call, self-contained, dated if time-sensitive. Never include account numbers, passwords, PINs or SSNs. Call search_facts first to avoid duplicates; use update_fact to change an existing one.",
			Schema: obj(map[string]any{
				"category": map[string]any{"type": "string", "enum": categories},
				"content":  prop("string", "the fact, e.g. \"Wants to max the Roth IRA every year, front-loaded in January\""),
			}, "category", "content"),
			Call: func(ctx context.Context, args json.RawMessage) (any, error) {
				var a struct{ Category, Content string }
				if err := json.Unmarshal(args, &a); err != nil {
					return nil, err
				}
				f, err := m.store.addFact(ctx, a.Category, a.Content, conv)
				if err != nil {
					return nil, err
				}
				m.notify(conv, map[string]any{"type": "fact", "op": "remembered", "fact": f})
				return map[string]any{"saved": f}, nil
			},
		},
		{
			Name:        "update_fact",
			Description: "Replace a fact with a new version. The old one is kept as superseded history.",
			Schema:      obj(map[string]any{"id": prop("integer", "fact id"), "content": prop("string", "the new content")}, "id", "content"),
			Call: func(ctx context.Context, args json.RawMessage) (any, error) {
				var a struct {
					ID      int64
					Content string
				}
				if err := json.Unmarshal(args, &a); err != nil {
					return nil, err
				}
				old, nu, err := m.store.supersedeFact(ctx, a.ID, a.Content, conv)
				if err != nil {
					return nil, err
				}
				m.notify(conv, map[string]any{"type": "fact", "op": "updated", "fact": nu, "previous": old})
				return map[string]any{"updated": nu, "supersedes": old.ID}, nil
			},
		},
		{
			Name:        "forget_fact",
			Description: "Forget a fact that is wrong or no longer true.",
			Schema:      obj(map[string]any{"id": prop("integer", "fact id")}, "id"),
			Call: func(ctx context.Context, args json.RawMessage) (any, error) {
				var a struct{ ID int64 }
				if err := json.Unmarshal(args, &a); err != nil {
					return nil, err
				}
				f, err := m.store.forgetFact(ctx, a.ID)
				if err != nil {
					return nil, err
				}
				m.notify(conv, map[string]any{"type": "fact", "op": "forgotten", "fact": f})
				return map[string]any{"forgotten": a.ID}, nil
			},
		},
		{
			Name:        "search_facts",
			Description: "Search active long-term memory facts by keywords (best matches first).",
			Schema:      obj(map[string]any{"query": prop("string", "keywords")}, "query"),
			Call: func(ctx context.Context, args json.RawMessage) (any, error) {
				var a struct{ Query string }
				if err := json.Unmarshal(args, &a); err != nil {
					return nil, err
				}
				fs, err := m.store.searchFacts(ctx, a.Query)
				return map[string]any{"facts": fs}, err
			},
		},
	}
}

// snapshot builds a fresh snapshot from live data and the planning tables.
func (m *Module) snapshot(ctx context.Context) (Snapshot, error) {
	cur, err := m.deps.Current(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	in := snapInput{Now: time.Now(), Cur: cur}
	if in.Labels, err = m.store.labels(ctx); err != nil {
		return Snapshot{}, err
	}
	if in.Targets, err = m.store.targets(ctx); err != nil {
		return Snapshot{}, err
	}
	if in.Goals, err = m.store.goals(ctx); err != nil {
		return Snapshot{}, err
	}
	if in.Income, err = m.store.incomes(ctx); err != nil {
		return Snapshot{}, err
	}
	if in.Trend, err = m.store.trend(ctx, 90); err != nil {
		return Snapshot{}, err
	}
	return buildSnapshot(in), nil
}

// --- calculate ---------------------------------------------------------------

// evalExpr evaluates + - * / arithmetic exactly (go/constant rationals, so
// 0.1+0.2 is 0.3). "$" and thousands commas are ignored.
func evalExpr(s string) (string, error) {
	clean := strings.NewReplacer("$", "", ",", "").Replace(s)
	e, err := parser.ParseExpr(clean)
	if err != nil {
		return "", fmt.Errorf("can't parse %q: use numbers, + - * / and parentheses", s)
	}
	v, err := evalNode(e)
	if err != nil {
		return "", err
	}
	f, _ := constant.Float64Val(constant.ToFloat(v))
	return strconv.FormatFloat(math.Round(f*1e6)/1e6, 'f', -1, 64), nil
}

func evalNode(n ast.Expr) (constant.Value, error) {
	switch n := n.(type) {
	case *ast.BasicLit:
		if n.Kind == token.INT || n.Kind == token.FLOAT {
			return constant.MakeFromLiteral(n.Value, n.Kind, 0), nil
		}
	case *ast.ParenExpr:
		return evalNode(n.X)
	case *ast.UnaryExpr:
		if n.Op == token.SUB || n.Op == token.ADD {
			x, err := evalNode(n.X)
			if err != nil {
				return nil, err
			}
			return constant.UnaryOp(n.Op, x, 0), nil
		}
	case *ast.BinaryExpr:
		switch n.Op {
		case token.ADD, token.SUB, token.MUL, token.QUO:
			x, err := evalNode(n.X)
			if err != nil {
				return nil, err
			}
			y, err := evalNode(n.Y)
			if err != nil {
				return nil, err
			}
			if n.Op == token.QUO && constant.Sign(y) == 0 {
				return nil, errors.New("division by zero")
			}
			// QUO on two ints is exact rational division, not truncation.
			return constant.BinaryOp(x, n.Op, y), nil
		}
	}
	return nil, errors.New("only numbers, + - * / and parentheses are supported")
}

type rebalanceReq struct {
	Account      string  `json:"account"`
	Ticker       string  `json:"ticker"`
	TargetPct    float64 `json:"target_pct"`
	Contribution float64 `json:"contribution"`
}

type trade struct {
	Dollars string  `json:"dollars"` // positive = buy, negative = sell/trim
	Shares  float64 `json:"shares"`
}

// rebalance sizes the trade that brings ticker to target_pct of the scope
// (one account, or every invested position). With total T, current value v,
// and target p:
//   - within the current balance (fund it by selling others / idle cash): x = pT − v
//   - with only new money added:  (v+x)/(T+x) = p  →  x = (pT − v)/(1 − p)
//   - with a known contribution c: x = p(T+c) − v
func (m *Module) rebalance(ctx context.Context, s Snapshot, r rebalanceReq) (any, error) {
	if r.TargetPct < 0 || r.TargetPct >= 100 {
		return nil, errors.New("target_pct must be between 0 and 100 (exclusive)")
	}
	scope, ref := "portfolio", ""
	if r.Account != "" {
		for _, a := range s.Accounts {
			if a.Ref == r.Account || strings.Contains(strings.ToLower(a.Name), strings.ToLower(r.Account)) {
				scope, ref = a.Name, a.Ref
				break
			}
		}
		if ref == "" {
			return nil, fmt.Errorf("no account matches %q; call get_accounts for names", r.Account)
		}
	}
	var total, val, cash, price int64
	for _, h := range s.Holdings {
		if ref != "" && h.AccountRef != ref {
			continue
		}
		total += h.valueCents
		if h.AssetClass == "cash" {
			cash += h.valueCents
		}
		if strings.EqualFold(h.Ticker, r.Ticker) {
			val += h.valueCents
			price = h.priceCents
		}
	}
	if price == 0 {
		q, _, err := m.deps.Quote(ctx, r.Ticker)
		if err != nil {
			return nil, fmt.Errorf("no price for %s: %w", r.Ticker, err)
		}
		price = q.Cents
	}
	p := r.TargetPct / 100
	mk := func(cents float64) trade {
		c := int64(math.Round(cents))
		sh := 0.0
		if price > 0 {
			sh = math.Round(cents/float64(price)*1e4) / 1e4
		}
		return trade{Dollars: signedUSD(c), Shares: sh}
	}
	T, v := float64(total), float64(val)
	out := map[string]any{
		"scope": scope, "ticker": strings.ToUpper(r.Ticker), "price": usd(price),
		"scopeTotal": usd(total), "currentValue": usd(val), "currentPct": pct(val, total),
		"targetPct": r.TargetPct, "uninvestedCashInScope": usd(cash),
		"tradeWithinCurrentBalance": mk(p*T - v),
		"tradeWithNewMoneyOnly":     mk((p*T - v) / (1 - p)),
	}
	if r.Contribution > 0 {
		c := r.Contribution * 100
		out["contribution"] = usd(int64(math.Round(c)))
		out["tradeWithContribution"] = mk(p*(T+c) - v)
	}
	return out, nil
}
