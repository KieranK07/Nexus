package networth

import (
	"context"
	"database/sql"
)

// store is the persistence layer for holdings, manual balances, and snapshots.
type store struct{ db *sql.DB }

// Holding is one tradable position. Qty is the exact decimal string as entered.
type Holding struct {
	ID     int64  `json:"id"`
	Ticker string `json:"ticker"`
	Qty    string `json:"qty"`
	Type   string `json:"type"` // equity | crypto
	Label  string `json:"label"`
}

// Balance is one manually-tracked cash or liability amount (integer cents).
type Balance struct {
	ID          int64  `json:"id"`
	Label       string `json:"label"`
	AmountCents int64  `json:"amountCents"`
	Amount      string `json:"amount"` // formatted for display
	Kind        string `json:"kind"`   // cash | liability
	UpdatedAt   string `json:"updatedAt"`
}

// Totals are the four headline figures (integer cents).
type Totals struct {
	TotalCents       int64
	LiquidCents      int64
	InvestedCents    int64
	LiabilitiesCents int64
}

func (s *store) listHoldings(ctx context.Context) ([]Holding, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, ticker, qty, type, label FROM holdings ORDER BY type, ticker`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Holding
	for rows.Next() {
		var h Holding
		if err := rows.Scan(&h.ID, &h.Ticker, &h.Qty, &h.Type, &h.Label); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// upsertHolding inserts a new position or updates qty/label of an existing one.
// When id > 0 it updates that row; otherwise it upserts on (ticker, type).
func (s *store) upsertHolding(ctx context.Context, h Holding) error {
	if h.ID > 0 {
		_, err := s.db.ExecContext(ctx,
			`UPDATE holdings SET ticker=?, qty=?, type=?, label=?,
			   updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`,
			h.Ticker, h.Qty, h.Type, h.Label, h.ID)
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO holdings (ticker, qty, type, label) VALUES (?,?,?,?)
		 ON CONFLICT(ticker, type) DO UPDATE SET qty=excluded.qty, label=excluded.label,
		   updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')`,
		h.Ticker, h.Qty, h.Type, h.Label)
	return err
}

func (s *store) deleteHolding(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM holdings WHERE id=?`, id)
	return err
}

func (s *store) listBalances(ctx context.Context) ([]Balance, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, label, amount_cents, kind, updated_at FROM manual_balances ORDER BY kind, label`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Balance
	for rows.Next() {
		var b Balance
		if err := rows.Scan(&b.ID, &b.Label, &b.AmountCents, &b.Kind, &b.UpdatedAt); err != nil {
			return nil, err
		}
		b.Amount = formatMoney(b.AmountCents)
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *store) balanceByLabel(ctx context.Context, label string) (Balance, bool, error) {
	var b Balance
	err := s.db.QueryRowContext(ctx,
		`SELECT id, label, amount_cents, kind, updated_at FROM manual_balances WHERE label = ? LIMIT 1`,
		label).Scan(&b.ID, &b.Label, &b.AmountCents, &b.Kind, &b.UpdatedAt)
	if err == sql.ErrNoRows {
		return Balance{}, false, nil
	}
	if err != nil {
		return Balance{}, false, err
	}
	b.Amount = formatMoney(b.AmountCents)
	return b, true, nil
}

// upsertBalance inserts a new balance or, when id > 0, updates that row.
func (s *store) upsertBalance(ctx context.Context, b Balance) error {
	if b.ID > 0 {
		_, err := s.db.ExecContext(ctx,
			`UPDATE manual_balances SET label=?, amount_cents=?, kind=?,
			   updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`,
			b.Label, b.AmountCents, b.Kind, b.ID)
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO manual_balances (label, amount_cents, kind) VALUES (?,?,?)`,
		b.Label, b.AmountCents, b.Kind)
	return err
}

func (s *store) deleteBalance(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM manual_balances WHERE id=?`, id)
	return err
}

func (s *store) insertSnapshot(ctx context.Context, t Totals) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO nw_snapshots (total_cents, liquid_cents, invested_cents, liabilities_cents)
		 VALUES (?,?,?,?)`,
		t.TotalCents, t.LiquidCents, t.InvestedCents, t.LiabilitiesCents)
	return err
}

// insertSnapshotAt inserts a snapshot with an explicit captured_at, used by the
// history backfill to seed reconstructed past points.
func (s *store) insertSnapshotAt(ctx context.Context, capturedAt string, t Totals) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO nw_snapshots (captured_at, total_cents, liquid_cents, invested_cents, liabilities_cents)
		 VALUES (?,?,?,?,?)`,
		capturedAt, t.TotalCents, t.LiquidCents, t.InvestedCents, t.LiabilitiesCents)
	return err
}

// deleteAllSnapshots clears the snapshot history (the backfill reseeds it).
func (s *store) deleteAllSnapshots(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM nw_snapshots`)
	return err
}

// snapshotInLastDay reports whether a snapshot was taken in the last 20 hours,
// so the daily post-sync snapshot doesn't pile up multiple points per day.
func (s *store) snapshotInLastDay(ctx context.Context) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM nw_snapshots WHERE captured_at > datetime('now','-20 hours')`).Scan(&n)
	return n > 0, err
}

// snapshotForDelta returns the total to compare against for the 30-day delta:
// the most recent snapshot at least 30 days old, or — if none is that old — the
// earliest snapshot we have. ok is false when there are no snapshots at all.
func (s *store) snapshotForDelta(ctx context.Context) (cents int64, ok bool, err error) {
	err = s.db.QueryRowContext(ctx,
		`SELECT total_cents FROM nw_snapshots
		  WHERE captured_at <= datetime('now','-30 days')
		  ORDER BY captured_at DESC LIMIT 1`).Scan(&cents)
	if err == nil {
		return cents, true, nil
	}
	if err != sql.ErrNoRows {
		return 0, false, err
	}
	err = s.db.QueryRowContext(ctx,
		`SELECT total_cents FROM nw_snapshots ORDER BY captured_at ASC LIMIT 1`).Scan(&cents)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	return cents, err == nil, err
}

// sparkCents returns up to the last 60 snapshot totals, oldest → newest, so the
// hero sparkline can render a meaningful history curve (e.g. weekly backfill).
func (s *store) sparkCents(ctx context.Context) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT total_cents FROM nw_snapshots ORDER BY captured_at DESC LIMIT 60`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var desc []int64
	for rows.Next() {
		var c int64
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		desc = append(desc, c)
	}
	// Reverse to oldest → newest for the polyline.
	out := make([]int64, len(desc))
	for i, c := range desc {
		out[len(desc)-1-i] = c
	}
	return out, rows.Err()
}

// staleness returns the age in days since the most-recently-updated manual
// balance and whether any balances exist. Using MAX (not MIN) means touching any
// balance clears the nudge — otherwise one rarely-edited row nags forever.
func (s *store) staleness(ctx context.Context) (days float64, hasBalances bool, err error) {
	var d sql.NullFloat64
	err = s.db.QueryRowContext(ctx,
		`SELECT julianday('now') - julianday(MAX(updated_at)) FROM manual_balances`).Scan(&d)
	if err != nil {
		return 0, false, err
	}
	if !d.Valid {
		return 0, false, nil
	}
	return d.Float64, true, nil
}

// recentSnapshot reports whether a snapshot was captured within the last 28
// days, so the monthly job doesn't double-insert on restarts.
func (s *store) recentSnapshot(ctx context.Context) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM nw_snapshots WHERE captured_at > datetime('now','-28 days')`).Scan(&n)
	return n > 0, err
}

// lastSnapshotAt returns the captured_at of the most recent snapshot (or "").
func (s *store) lastSnapshotAt(ctx context.Context) (string, error) {
	var at sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT MAX(captured_at) FROM nw_snapshots`).Scan(&at)
	if err != nil {
		return "", err
	}
	return at.String, nil
}
