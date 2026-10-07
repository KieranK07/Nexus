package networth

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"nexus/internal/audit"
	"nexus/internal/crypto"
)

// plaidClient syncs bank balances from Plaid (https://plaid.com/docs) — the free
// bank-aggregation path (Trial plan: real data, up to 10 linked banks, no cost).
// The owner links a bank in the browser via Plaid Link, which returns a public
// token; we exchange it for a long-lived access token, store it encrypted, and
// pull balances on a schedule.
type plaidClient struct {
	db     *sql.DB
	cipher *crypto.Cipher
	audit  *audit.Logger
	httpc  *http.Client

	clientID string
	secret   string
	env      string // sandbox | production
}

// PlaidDeps are the Plaid-specific settings from config.
type PlaidDeps struct {
	ClientID string
	Secret   string
	Env      string
}

func newPlaid(db *sql.DB, cipher *crypto.Cipher, a *audit.Logger, httpc *http.Client, d PlaidDeps) *plaidClient {
	env := strings.ToLower(strings.TrimSpace(d.Env))
	if env == "" {
		env = "sandbox"
	}
	return &plaidClient{
		db: db, cipher: cipher, audit: a, httpc: httpc,
		clientID: strings.TrimSpace(d.ClientID),
		secret:   strings.TrimSpace(d.Secret),
		env:      env,
	}
}

// configured reports whether Plaid credentials are set (Link can be offered).
func (p *plaidClient) configured() bool { return p.clientID != "" && p.secret != "" }

func (p *plaidClient) baseURL() string {
	if p.env == "production" {
		return "https://production.plaid.com"
	}
	return "https://sandbox.plaid.com"
}

// PlaidAccount is one linked account's last-synced balance.
type PlaidAccount struct {
	ID           string         `json:"id"`
	Institution  string         `json:"institution"`
	Name         string         `json:"name"`
	Mask         string         `json:"mask"`
	Kind         string         `json:"kind"`    // cash | liability
	Subtype      string         `json:"subtype"` // Plaid subtype: roth, ira, brokerage, savings, credit card, ...
	Currency     string         `json:"currency"`
	BalanceCents int64          `json:"balanceCents"`
	Balance      string         `json:"balance"`
	SyncedAt     string         `json:"syncedAt"`
	Holdings     []PlaidHolding `json:"holdings,omitempty"` // per-stock positions (brokerage accounts)
}

// PlaidHolding is one security position inside a brokerage account, from
// /investments/holdings/get. Money fields are pre-formatted; the UI does no math.
type PlaidHolding struct {
	Ticker     string `json:"ticker"`
	Name       string `json:"name"`
	Qty        string `json:"qty"`
	Price      string `json:"price"`
	PriceCents int64  `json:"priceCents"`
	Value      string `json:"value"`
	ValueCents int64  `json:"valueCents"`
	Change     string `json:"change"`    // day change value, e.g. "+$12.40"
	ChangePct  string `json:"changePct"` // e.g. "+1.2%"
	ChangePos  bool   `json:"changePos"`
	HasChange  bool   `json:"hasChange"`
	// CostBasisCents is Plaid's total cost basis for the position; nil when the
	// institution doesn't report it.
	CostBasisCents *int64 `json:"costBasisCents,omitempty"`
}

// PlaidItem is one linked institution. The id is what DELETE
// /api/networth/plaid/items/{id} takes — without it in the payload the browser
// has no way to name the bank it wants to unlink.
type PlaidItem struct {
	ID          string `json:"id"`
	Institution string `json:"institution"`
	LastError   string `json:"lastError"`
}

type plaidStatus struct {
	Enabled     bool           `json:"enabled"`     // credentials present
	Environment string         `json:"environment"` // sandbox | production
	Connected   bool           `json:"connected"`   // at least one linked bank
	LastSyncAt  string         `json:"lastSyncAt"`
	LastError   string         `json:"lastError"`
	Items       []PlaidItem    `json:"items"` // linked banks, for unlinking
	Accounts    []PlaidAccount `json:"accounts"`
}

func (p *plaidClient) status(ctx context.Context) (plaidStatus, error) {
	out := plaidStatus{
		Enabled:     p.configured(),
		Environment: p.env,
		Items:       []PlaidItem{},
		Accounts:    []PlaidAccount{},
	}

	itemRows, err := p.db.QueryContext(ctx,
		`SELECT id, institution, last_error FROM plaid_items ORDER BY institution`)
	if err != nil {
		return out, err
	}
	defer itemRows.Close()
	for itemRows.Next() {
		var it PlaidItem
		if err := itemRows.Scan(&it.ID, &it.Institution, &it.LastError); err != nil {
			return out, err
		}
		out.Items = append(out.Items, it)
	}
	if err := itemRows.Err(); err != nil {
		return out, err
	}
	out.Connected = len(out.Items) > 0

	_ = p.db.QueryRowContext(ctx, `SELECT last_sync_at FROM plaid_sync WHERE id = 1`).Scan(&out.LastSyncAt)

	var itemErr sql.NullString
	_ = p.db.QueryRowContext(ctx,
		`SELECT last_error FROM plaid_items WHERE last_error != '' ORDER BY created_at DESC LIMIT 1`).Scan(&itemErr)
	out.LastError = itemErr.String

	byAccount, err := p.holdingsByAccount(ctx)
	if err != nil {
		return out, err
	}

	rows, err := p.db.QueryContext(ctx, `
		SELECT id, institution, name, mask, kind, subtype, currency, balance_cents, synced_at
		  FROM plaid_accounts ORDER BY institution, name`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var a PlaidAccount
		if err := rows.Scan(&a.ID, &a.Institution, &a.Name, &a.Mask, &a.Kind, &a.Subtype, &a.Currency, &a.BalanceCents, &a.SyncedAt); err != nil {
			return out, err
		}
		if a.Kind == "liability" {
			a.Balance = "-" + formatMoney(a.BalanceCents)
		} else {
			a.Balance = formatMoney(a.BalanceCents)
		}
		a.Holdings = byAccount[a.ID]
		out.Accounts = append(out.Accounts, a)
	}
	return out, rows.Err()
}

// holdingsByAccount loads stored positions grouped by account_id, formatting the
// money strings and deriving each position's day change from its previous close.
func (p *plaidClient) holdingsByAccount(ctx context.Context) (map[string][]PlaidHolding, error) {
	rows, err := p.db.QueryContext(ctx, `
		SELECT account_id, ticker, name, qty, price_cents, value_cents, close_cents, cost_basis_cents
		  FROM plaid_holdings ORDER BY value_cents DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]PlaidHolding{}
	for rows.Next() {
		var acct string
		var priceC, valueC, closeC int64
		var basis sql.NullInt64
		var h PlaidHolding
		if err := rows.Scan(&acct, &h.Ticker, &h.Name, &h.Qty, &priceC, &valueC, &closeC, &basis); err != nil {
			return nil, err
		}
		if basis.Valid {
			h.CostBasisCents = &basis.Int64
		}
		h.Price = formatMoney(priceC)
		h.PriceCents = priceC
		h.Value = formatMoney(valueC)
		h.ValueCents = valueC
		// Day change vs previous close, when both prices are known and differ.
		if closeC > 0 && priceC != closeC {
			diff := priceC - closeC
			h.ChangePos = diff >= 0
			sign := "+"
			if diff < 0 {
				sign = "-"
			}
			mag := diff
			if mag < 0 {
				mag = -mag
			}
			h.Change = sign + formatMoney(mag)
			h.ChangePct = fmt.Sprintf("%s%.1f%%", sign, math.Abs(float64(diff)/float64(closeC))*100)
			h.HasChange = true
		}
		out[acct] = append(out[acct], h)
	}
	return out, rows.Err()
}

// post calls a Plaid endpoint. Plaid takes client_id/secret in the JSON body, so
// they are merged into every request payload.
func (p *plaidClient) post(ctx context.Context, path string, body map[string]any, out any) error {
	if body == nil {
		body = map[string]any{}
	}
	body["client_id"] = p.clientID
	body["secret"] = p.secret
	buf, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL()+path, bytes.NewReader(buf))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := p.httpc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		// Plaid returns a structured error; surface its message when present.
		var pe struct {
			ErrorMessage string `json:"error_message"`
			ErrorCode    string `json:"error_code"`
		}
		if json.Unmarshal(raw, &pe) == nil && pe.ErrorMessage != "" {
			return fmt.Errorf("plaid: %s", pe.ErrorMessage)
		}
		return fmt.Errorf("plaid %s responded %d", path, resp.StatusCode)
	}
	return json.Unmarshal(raw, out)
}

// createLinkToken mints a short-lived link_token that the browser hands to Plaid
// Link to start the bank-login flow.
func (p *plaidClient) createLinkToken(ctx context.Context) (string, error) {
	if !p.configured() {
		return "", errors.New("Plaid is not configured (set PLAID_CLIENT_ID and PLAID_SECRET)")
	}
	var out struct {
		LinkToken string `json:"link_token"`
	}
	// transactions stays the required product (so ordinary banks still link);
	// investments is consented-but-optional, so brokerage items like Robinhood
	// expose per-stock holdings without excluding non-investment institutions.
	err := p.post(ctx, "/link/token/create", map[string]any{
		"client_name":                   "Nexus",
		"user":                          map[string]any{"client_user_id": "nexus-owner"},
		"products":                      []string{"transactions"},
		"additional_consented_products": []string{"investments"},
		"country_codes":                 []string{"US"},
		"language":                      "en",
	}, &out)
	if err != nil {
		return "", err
	}
	return out.LinkToken, nil
}

// exchange trades the Link public_token for a durable access_token, stores the
// item, and runs a first sync.
func (p *plaidClient) exchange(ctx context.Context, publicToken, institution string) error {
	publicToken = strings.TrimSpace(publicToken)
	if publicToken == "" {
		return errors.New("public token is required")
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ItemID      string `json:"item_id"`
	}
	if err := p.post(ctx, "/item/public_token/exchange", map[string]any{
		"public_token": publicToken,
	}, &out); err != nil {
		return err
	}
	enc, err := p.cipher.EncryptString(out.AccessToken)
	if err != nil {
		return err
	}
	_, err = p.db.ExecContext(ctx, `
		INSERT INTO plaid_items (id, institution, access_token_enc, last_error)
		VALUES (?, ?, ?, '')
		ON CONFLICT(id) DO UPDATE SET
			institution = excluded.institution,
			access_token_enc = excluded.access_token_enc,
			last_error = ''`,
		out.ItemID, strings.TrimSpace(institution), enc)
	if err != nil {
		return err
	}
	p.audit.LogEvent(ctx, audit.EventStateChange, "plaid item linked ("+institution+")")
	return p.sync(ctx)
}

func (p *plaidClient) removeItem(ctx context.Context, id string) error {
	// Best-effort revoke at Plaid, then drop locally regardless.
	if tok, ok := p.accessToken(ctx, id); ok {
		var out struct{ Removed bool `json:"removed"` }
		_ = p.post(ctx, "/item/remove", map[string]any{"access_token": tok}, &out)
	}
	if _, err := p.db.ExecContext(ctx, `DELETE FROM plaid_accounts WHERE item_id = ?`, id); err != nil {
		return err
	}
	if _, err := p.db.ExecContext(ctx, `DELETE FROM plaid_items WHERE id = ?`, id); err != nil {
		return err
	}
	p.audit.LogEvent(ctx, audit.EventStateChange, "plaid item removed")
	return nil
}

func (p *plaidClient) accessToken(ctx context.Context, itemID string) (string, bool) {
	var enc string
	if err := p.db.QueryRowContext(ctx,
		`SELECT access_token_enc FROM plaid_items WHERE id = ?`, itemID).Scan(&enc); err != nil {
		return "", false
	}
	tok, err := p.cipher.DecryptString(enc)
	if err != nil {
		return "", false
	}
	return tok, true
}

type plaidItem struct{ id, institution, token string }

func (p *plaidClient) listItems(ctx context.Context) ([]plaidItem, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT id, institution, access_token_enc FROM plaid_items`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []plaidItem
	for rows.Next() {
		var it plaidItem
		var enc string
		if err := rows.Scan(&it.id, &it.institution, &enc); err != nil {
			return nil, err
		}
		tok, err := p.cipher.DecryptString(enc)
		if err != nil {
			continue
		}
		it.token = tok
		out = append(out, it)
	}
	return out, rows.Err()
}

// sync pulls balances for every linked item and replaces the account rows. It is
// a no-op when nothing is linked, so the scheduled job is always safe to run.
func (p *plaidClient) sync(ctx context.Context) error {
	items, err := p.listItems(ctx)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return nil
	}

	var firstErr error
	total := 0
	for _, it := range items {
		n, err := p.syncItem(ctx, it)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			_, _ = p.db.ExecContext(ctx, `UPDATE plaid_items SET last_error = ? WHERE id = ?`, err.Error(), it.id)
			continue
		}
		_, _ = p.db.ExecContext(ctx, `UPDATE plaid_items SET last_error = '' WHERE id = ?`, it.id)
		total += n
	}

	_, _ = p.db.ExecContext(ctx, `
		INSERT INTO plaid_sync (id, last_sync_at) VALUES (1, strftime('%Y-%m-%dT%H:%M:%fZ','now'))
		ON CONFLICT(id) DO UPDATE SET last_sync_at = excluded.last_sync_at`)
	if firstErr != nil {
		return firstErr
	}
	p.audit.LogEvent(ctx, audit.EventStateChange, fmt.Sprintf("plaid synced %d accounts", total))
	return nil
}

func (p *plaidClient) syncItem(ctx context.Context, it plaidItem) (int, error) {
	var out struct {
		Accounts []struct {
			ID       string  `json:"account_id"`
			Name     string  `json:"name"`
			Mask     string  `json:"mask"`
			Type     string  `json:"type"` // depository | credit | loan | investment
			Subtype  *string `json:"subtype"`
			Balances struct {
				Available    *float64 `json:"available"`
				Current      *float64 `json:"current"`
				CurrencyCode *string  `json:"iso_currency_code"`
			} `json:"balances"`
		} `json:"accounts"`
	}
	if err := p.post(ctx, "/accounts/balance/get", map[string]any{"access_token": it.token}, &out); err != nil {
		return 0, err
	}

	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// Replace-all for this item so closed accounts disappear.
	if _, err := tx.ExecContext(ctx, `DELETE FROM plaid_accounts WHERE item_id = ?`, it.id); err != nil {
		return 0, err
	}

	n := 0
	for _, a := range out.Accounts {
		// Map Plaid account type → net-worth bucket: credit/loan are liabilities
		// (current = owed), investment/brokerage (e.g. Robinhood) count as
		// invested at their total value, and everything else (depository) is cash.
		kind := "cash"
		val := a.Balances.Available
		switch a.Type {
		case "credit", "loan":
			kind = "liability"
			val = a.Balances.Current
		case "investment", "brokerage":
			kind = "invested"
			val = a.Balances.Current
		}
		if val == nil {
			val = a.Balances.Current
		}
		if val == nil {
			continue // no balance reported
		}
		// Keep the sign. compute() does Invested + Liquid - Liabilities, so a
		// signed value is already correct for every bucket: an overdrawn current
		// account (cash, negative) subtracts, an overpaid credit card
		// (liability, negative) adds back, a margin balance (invested, negative)
		// subtracts. Taking the magnitude here made an overdraft *increase* net
		// worth.
		cents := int64(math.Round(*val * 100))
		cur := "USD"
		if a.Balances.CurrencyCode != nil && *a.Balances.CurrencyCode != "" {
			cur = *a.Balances.CurrencyCode
		}
		subtype := ""
		if a.Subtype != nil {
			subtype = *a.Subtype
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO plaid_accounts (id, item_id, institution, name, mask, kind, subtype, currency, balance_cents, synced_at)
			VALUES (?,?,?,?,?,?,?,?,?, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
			a.ID, it.id, it.institution, a.Name, a.Mask, kind, subtype, cur, cents); err != nil {
			return 0, err
		}
		n++
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}

	// Best-effort: pull per-stock positions for brokerage items (e.g. Robinhood).
	// A failure here (institution doesn't support investments, or the item wasn't
	// consented for it) must not fail the balance sync — the account still shows
	// its total. Positions just stay empty until re-linked with investments.
	if err := p.syncHoldings(ctx, it); err != nil {
		_, _ = p.db.ExecContext(ctx, `DELETE FROM plaid_holdings WHERE item_id = ?`, it.id)
	}
	return n, nil
}

// syncHoldings replaces the stored positions for one item from Plaid's
// investments product. Joins each holding to its security for the ticker, name,
// and previous close.
func (p *plaidClient) syncHoldings(ctx context.Context, it plaidItem) error {
	var out struct {
		Holdings []struct {
			AccountID        string   `json:"account_id"`
			SecurityID       string   `json:"security_id"`
			Quantity         float64  `json:"quantity"`
			InstitutionPrice *float64 `json:"institution_price"`
			InstitutionValue *float64 `json:"institution_value"`
			CostBasis        *float64 `json:"cost_basis"`
			CurrencyCode     *string  `json:"iso_currency_code"`
		} `json:"holdings"`
		Securities []struct {
			SecurityID string   `json:"security_id"`
			Ticker     *string  `json:"ticker_symbol"`
			Name       *string  `json:"name"`
			ClosePrice *float64 `json:"close_price"`
			Type       string   `json:"type"`
		} `json:"securities"`
	}
	if err := p.post(ctx, "/investments/holdings/get", map[string]any{"access_token": it.token}, &out); err != nil {
		return err
	}

	type secInfo struct {
		ticker, name string
		close        float64
	}
	sec := make(map[string]secInfo, len(out.Securities))
	for _, s := range out.Securities {
		si := secInfo{}
		if s.Ticker != nil {
			si.ticker = strings.TrimSpace(*s.Ticker)
		}
		if s.Name != nil {
			si.name = strings.TrimSpace(*s.Name)
		}
		if s.ClosePrice != nil {
			si.close = *s.ClosePrice
		}
		sec[s.SecurityID] = si
	}

	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM plaid_holdings WHERE item_id = ?`, it.id); err != nil {
		return err
	}
	for _, h := range out.Holdings {
		s := sec[h.SecurityID]
		ticker := s.ticker
		if ticker == "" {
			ticker = s.name // fall back to the security name (e.g. cash, options)
		}
		price := 0.0
		if h.InstitutionPrice != nil {
			price = *h.InstitutionPrice
		} else {
			price = s.close
		}
		value := 0.0
		if h.InstitutionValue != nil {
			value = *h.InstitutionValue
		} else {
			value = price * h.Quantity
		}
		cur := "USD"
		if h.CurrencyCode != nil && *h.CurrencyCode != "" {
			cur = *h.CurrencyCode
		}
		var basis any // NULL when the institution doesn't report it
		if h.CostBasis != nil {
			basis = int64(math.Round(*h.CostBasis * 100))
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO plaid_holdings (item_id, account_id, institution, ticker, name, qty, price_cents, value_cents, close_cents, cost_basis_cents, currency, synced_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
			it.id, h.AccountID, it.institution, ticker, s.name, formatShareQty(h.Quantity),
			int64(math.Round(price*100)), int64(math.Round(value*100)), int64(math.Round(s.close*100)), basis, cur); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// formatShareQty renders a brokerage share quantity without trailing zeros
// (whole shares show no decimals, fractional shares keep up to 4 places).
func formatShareQty(q float64) string {
	s := strconv.FormatFloat(q, 'f', 4, 64)
	s = strings.TrimRight(s, "0")
	return strings.TrimRight(s, ".")
}

// plaidTxn is one transaction reduced to what net-worth reconstruction needs.
// Amount uses Plaid's sign convention: positive = money out of the account.
type plaidTxn struct {
	Date   string  // YYYY-MM-DD
	Amount float64 // signed dollars
	Kind   string  // cash | liability (investment txns are excluded)
}

// fetchTransactions pulls up to ~24 months of transactions across all items for
// the given cash/liability accounts, for historical balance reconstruction.
// Investment accounts are skipped (their value moves with the market, not
// transactions). Returns a friendly error while Plaid is still preparing data.
func (p *plaidClient) fetchTransactions(ctx context.Context, acctKind map[string]string) ([]plaidTxn, error) {
	items, err := p.listItems(ctx)
	if err != nil {
		return nil, err
	}
	end := time.Now().UTC()
	start := end.AddDate(-2, 0, 0)
	var out []plaidTxn
	for _, it := range items {
		offset := 0
		for {
			var resp struct {
				Transactions []struct {
					AccountID string  `json:"account_id"`
					Amount    float64 `json:"amount"`
					Date      string  `json:"date"`
				} `json:"transactions"`
				Total int `json:"total_transactions"`
			}
			err := p.post(ctx, "/transactions/get", map[string]any{
				"access_token": it.token,
				"start_date":   start.Format("2006-01-02"),
				"end_date":     end.Format("2006-01-02"),
				"options":      map[string]any{"count": 500, "offset": offset},
			}, &resp)
			if err != nil {
				if strings.Contains(err.Error(), "not yet ready") || strings.Contains(err.Error(), "PRODUCT_NOT_READY") {
					return nil, errors.New("transaction history isn't ready yet — wait a minute after linking, then try again")
				}
				return nil, err
			}
			for _, t := range resp.Transactions {
				k, ok := acctKind[t.AccountID]
				if !ok || k == "invested" {
					continue
				}
				out = append(out, plaidTxn{Date: t.Date, Amount: t.Amount, Kind: k})
			}
			offset += len(resp.Transactions)
			if len(resp.Transactions) == 0 || offset >= resp.Total {
				break
			}
		}
	}
	return out, nil
}

// investmentBuyDates returns the earliest BUY date per ticker across all linked
// brokerage items, from Plaid's /investments/transactions/get. Used by the
// history reconstruction to value a holding at $0 before it was acquired. Best
// effort: institutions without the investments product (or not yet consented)
// simply contribute nothing, and the holding falls back to held-throughout.
func (p *plaidClient) investmentBuyDates(ctx context.Context) (map[string]time.Time, error) {
	items, err := p.listItems(ctx)
	if err != nil {
		return nil, err
	}
	end := time.Now().UTC()
	start := end.AddDate(-5, 0, 0)
	out := map[string]time.Time{}
	for _, it := range items {
		offset := 0
		for {
			var resp struct {
				Securities []struct {
					SecurityID string  `json:"security_id"`
					Ticker     *string `json:"ticker_symbol"`
				} `json:"securities"`
				InvestmentTransactions []struct {
					SecurityID string  `json:"security_id"`
					Date       string  `json:"date"`
					Type       string  `json:"type"`     // buy | sell | cash | fee | ...
					Quantity   float64 `json:"quantity"` // signed; >0 on buys
				} `json:"investment_transactions"`
				Total int `json:"total_investment_transactions"`
			}
			err := p.post(ctx, "/investments/transactions/get", map[string]any{
				"access_token": it.token,
				"start_date":   start.Format("2006-01-02"),
				"end_date":     end.Format("2006-01-02"),
				"options":      map[string]any{"count": 500, "offset": offset},
			}, &resp)
			if err != nil {
				break // this item lacks investments — skip it, keep others
			}
			ticker := make(map[string]string, len(resp.Securities))
			for _, s := range resp.Securities {
				if s.Ticker != nil && strings.TrimSpace(*s.Ticker) != "" {
					ticker[s.SecurityID] = strings.ToUpper(strings.TrimSpace(*s.Ticker))
				}
			}
			for _, t := range resp.InvestmentTransactions {
				if t.Type != "buy" && t.Quantity <= 0 {
					continue
				}
				sym := ticker[t.SecurityID]
				if sym == "" {
					continue
				}
				d, perr := time.Parse("2006-01-02", t.Date)
				if perr != nil {
					continue
				}
				if cur, ok := out[sym]; !ok || d.Before(cur) {
					out[sym] = d
				}
			}
			offset += len(resp.InvestmentTransactions)
			if len(resp.InvestmentTransactions) == 0 || offset >= resp.Total {
				break
			}
		}
	}
	return out, nil
}

// --- HTTP handlers ---

func (m *Module) handlePlaidStatus(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), reqTimeout)
	defer cancel()
	st, err := m.plaid.status(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not load plaid status"})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (m *Module) handlePlaidLinkToken(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	token, err := m.plaid.createLinkToken(ctx)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"linkToken": token})
}

func (m *Module) handlePlaidExchange(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PublicToken string `json:"publicToken"`
		Institution string `json:"institution"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()
	if err := m.plaid.exchange(ctx, body.PublicToken, body.Institution); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	// Best-effort history rebuild. On a fresh link Plaid's transactions may not
	// be ready yet; refreshHistory falls back to a plain snapshot, and the next
	// Sync will fill in the full history once Plaid has it.
	m.refreshHistory(ctx)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (m *Module) handlePlaidSync(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	if err := m.plaid.sync(ctx); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	m.refreshHistory(ctx)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (m *Module) handlePlaidRemove(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "item id required"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := m.plaid.removeItem(ctx, id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not remove item"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
