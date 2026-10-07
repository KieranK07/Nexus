package advisor

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
)

// store is the advisor's persistence: conversations, messages, facts,
// summaries, settings, and the planning tables. Net-worth data is read, never
// copied (see snapshotInput).
type store struct{ db *sql.DB }

const now = `strftime('%Y-%m-%dT%H:%M:%fZ','now')`

var errNotFound = errors.New("not found")

// --- conversations & messages ---------------------------------------------

type Conversation struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	Kind        string `json:"kind"`
	SessionID   string `json:"-"`
	SessionMsgs int    `json:"-"`
	CreatedAt   string `json:"createdAt"`
	UpdatedAt   string `json:"updatedAt"`
}

type Message struct {
	ID        int64           `json:"id"`
	Role      string          `json:"role"`
	Content   string          `json:"content"`
	Context   string          `json:"context,omitempty"`
	Events    json.RawMessage `json:"events"`
	Model     string          `json:"model,omitempty"`
	CreatedAt string          `json:"createdAt"`
}

func (s *store) createConversation(ctx context.Context, kind, title string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO advisor_conversations (kind, title) VALUES (?,?)`, kind, title)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *store) conversation(ctx context.Context, id int64) (Conversation, error) {
	var c Conversation
	err := s.db.QueryRowContext(ctx, `SELECT id, title, kind, session_id, session_msgs, created_at, updated_at
		FROM advisor_conversations WHERE id = ?`, id).
		Scan(&c.ID, &c.Title, &c.Kind, &c.SessionID, &c.SessionMsgs, &c.CreatedAt, &c.UpdatedAt)
	if err == sql.ErrNoRows {
		return c, errNotFound
	}
	return c, err
}

func (s *store) conversations(ctx context.Context) ([]Conversation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, title, kind, session_id, session_msgs, created_at, updated_at
		FROM advisor_conversations ORDER BY updated_at DESC LIMIT 200`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Conversation{}
	for rows.Next() {
		var c Conversation
		if err := rows.Scan(&c.ID, &c.Title, &c.Kind, &c.SessionID, &c.SessionMsgs, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *store) deleteConversation(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM advisor_conversations WHERE id = ?`, id)
	return err
}

// setSession records the session a turn ran in. A new session id resets the
// per-session message count; the same id adds this turn's two messages.
func (s *store) setSession(ctx context.Context, id int64, sessionID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE advisor_conversations
		SET session_msgs = CASE WHEN session_id = ? THEN session_msgs + 2 ELSE 2 END,
		    session_id = ?, updated_at = `+now+` WHERE id = ?`, sessionID, sessionID, id)
	return err
}

// rotateSession drops the conversation's session so the next turn starts fresh
// with injected memory instead of resuming an ever-growing session.
func (s *store) rotateSession(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE advisor_conversations SET session_id = '', session_msgs = 0 WHERE id = ?`, id)
	return err
}

func (s *store) addMessage(ctx context.Context, conv int64, m Message) (int64, error) {
	if m.Events == nil {
		m.Events = json.RawMessage("[]")
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO advisor_messages (conversation_id, role, content, context, events, model)
		VALUES (?,?,?,?,?,?)`, conv, m.Role, m.Content, m.Context, string(m.Events), m.Model)
	if err != nil {
		return 0, err
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE advisor_conversations SET updated_at = `+now+` WHERE id = ?`, conv)
	return res.LastInsertId()
}

func (s *store) setContext(ctx context.Context, msgID int64, block string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE advisor_messages SET context = ? WHERE id = ?`, block, msgID)
	return err
}

// messages returns a conversation's messages after afterID, oldest first.
func (s *store) messages(ctx context.Context, conv, afterID int64) ([]Message, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, role, content, context, events, model, created_at
		FROM advisor_messages WHERE conversation_id = ? AND id > ? ORDER BY id`, conv, afterID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Message{}
	for rows.Next() {
		var m Message
		var ev string
		if err := rows.Scan(&m.ID, &m.Role, &m.Content, &m.Context, &ev, &m.Model, &m.CreatedAt); err != nil {
			return nil, err
		}
		m.Events = json.RawMessage(ev)
		out = append(out, m)
	}
	return out, rows.Err()
}

// --- facts -------------------------------------------------------------------

var categories = []string{"goal", "preference", "risk_tolerance", "decision", "life_event", "tax", "income", "constraint"}

type Fact struct {
	ID           int64   `json:"id"`
	Category     string  `json:"category"`
	Content      string  `json:"content"`
	SourceConv   *int64  `json:"sourceConversationId"`
	CreatedAt    string  `json:"createdAt"`
	UpdatedAt    string  `json:"updatedAt"`
	SupersededBy *int64  `json:"supersededBy"`
	ForgottenAt  *string `json:"forgottenAt"`
	Active       bool    `json:"active"`
}

// What must never be stored: SSNs, 8+ digit runs (account and card numbers,
// optionally space-grouped), and credentials. Dates and $12,000-style amounts
// pass: their digit runs are broken by - and ,.
var (
	ssnRe    = regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)
	digitsRe = regexp.MustCompile(`\d(?: ?\d){7,}`)
	credRe   = regexp.MustCompile(`(?i)\b(password|passcode|passphrase|pin|ssn|routing number)\b`)
)

func checkFact(category, content string) error {
	if strings.TrimSpace(content) == "" {
		return errors.New("content is empty")
	}
	if !validCategory(category) {
		return errors.New("category must be one of: " + strings.Join(categories, ", "))
	}
	if ssnRe.MatchString(content) || digitsRe.MatchString(content) || credRe.MatchString(content) {
		return errors.New("refused: facts must never contain account numbers, passwords, PINs or SSNs")
	}
	return nil
}

func validCategory(c string) bool {
	for _, k := range categories {
		if c == k {
			return true
		}
	}
	return false
}

const factCols = `id, category, content, source_conversation_id, created_at, updated_at, superseded_by, forgotten_at`

func scanFact(sc interface{ Scan(...any) error }) (Fact, error) {
	var f Fact
	var src, sup sql.NullInt64
	var forgot sql.NullString
	if err := sc.Scan(&f.ID, &f.Category, &f.Content, &src, &f.CreatedAt, &f.UpdatedAt, &sup, &forgot); err != nil {
		return f, err
	}
	if src.Valid {
		f.SourceConv = &src.Int64
	}
	if sup.Valid {
		f.SupersededBy = &sup.Int64
	}
	if forgot.Valid {
		f.ForgottenAt = &forgot.String
	}
	f.Active = !sup.Valid && !forgot.Valid
	return f, nil
}

func (s *store) fact(ctx context.Context, id int64) (Fact, error) {
	f, err := scanFact(s.db.QueryRowContext(ctx, `SELECT `+factCols+` FROM advisor_facts WHERE id = ?`, id))
	if err == sql.ErrNoRows {
		return f, errNotFound
	}
	return f, err
}

// facts lists facts, active ones only unless all is set.
func (s *store) facts(ctx context.Context, all bool) ([]Fact, error) {
	q := `SELECT ` + factCols + ` FROM advisor_facts`
	if !all {
		q += ` WHERE superseded_by IS NULL AND forgotten_at IS NULL`
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY category, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Fact{}
	for rows.Next() {
		f, err := scanFact(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func nullConv(conv int64) any {
	if conv <= 0 {
		return nil
	}
	return conv
}

func (s *store) addFact(ctx context.Context, category, content string, conv int64) (Fact, error) {
	content = strings.TrimSpace(content)
	if err := checkFact(category, content); err != nil {
		return Fact{}, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO advisor_facts (category, content, source_conversation_id) VALUES (?,?,?)`,
		category, content, nullConv(conv))
	if err != nil {
		return Fact{}, err
	}
	id, _ := res.LastInsertId()
	return s.fact(ctx, id)
}

// supersedeFact replaces an active fact with a new version (same category); the
// old row stays as history, pointing at the new one.
func (s *store) supersedeFact(ctx context.Context, id int64, content string, conv int64) (old, nu Fact, err error) {
	old, err = s.fact(ctx, id)
	if err != nil {
		return old, nu, err
	}
	if !old.Active {
		return old, nu, errors.New("fact #" + itoa(id) + " is not active (already superseded or forgotten)")
	}
	nu, err = s.addFact(ctx, old.Category, content, conv)
	if err != nil {
		return old, nu, err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE advisor_facts SET superseded_by = ?, updated_at = `+now+` WHERE id = ?`, nu.ID, id)
	return old, nu, err
}

func (s *store) forgetFact(ctx context.Context, id int64) (Fact, error) {
	f, err := s.fact(ctx, id)
	if err != nil {
		return f, err
	}
	if !f.Active {
		return f, errors.New("fact #" + itoa(id) + " is not active")
	}
	_, err = s.db.ExecContext(ctx, `UPDATE advisor_facts SET forgotten_at = `+now+`, updated_at = `+now+` WHERE id = ?`, id)
	return f, err
}

// undo reverses one advisor action from its chip: remembered → delete it;
// updated (id = the new fact) → delete it and reactivate the old; forgotten →
// restore it.
func (s *store) undo(ctx context.Context, op string, id int64) error {
	switch op {
	case "remembered":
		return s.deleteFact(ctx, id)
	case "updated":
		if _, err := s.db.ExecContext(ctx, `UPDATE advisor_facts SET superseded_by = NULL, updated_at = `+now+` WHERE superseded_by = ?`, id); err != nil {
			return err
		}
		return s.deleteFact(ctx, id)
	case "forgotten":
		_, err := s.db.ExecContext(ctx, `UPDATE advisor_facts SET forgotten_at = NULL, updated_at = `+now+` WHERE id = ?`, id)
		return err
	}
	return errors.New("unknown op")
}

// editFact is the owner's in-place correction from the MEMORY view.
func (s *store) editFact(ctx context.Context, id int64, category, content string) error {
	content = strings.TrimSpace(content)
	if err := checkFact(category, content); err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE advisor_facts SET category = ?, content = ?, updated_at = `+now+` WHERE id = ?`,
		category, content, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound
	}
	return nil
}

func (s *store) deleteFact(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM advisor_facts WHERE id = ?`, id)
	return err
}

// searchFacts ranks active facts by how many query words they contain.
// ponytail: LIKE scan, fine for hundreds of facts; FTS5 if it grows past that.
func (s *store) searchFacts(ctx context.Context, query string) ([]Fact, error) {
	all, err := s.facts(ctx, false)
	if err != nil {
		return nil, err
	}
	words := searchWords(query)
	type hit struct {
		f     Fact
		score int
	}
	var hits []hit
	for _, f := range all {
		text := strings.ToLower(f.Category + " " + f.Content)
		n := 0
		for _, w := range words {
			if strings.Contains(text, w) {
				n++
			}
		}
		if n > 0 || len(words) == 0 {
			hits = append(hits, hit{f, n})
		}
	}
	out := []Fact{}
	for n := len(words); n >= 0; n-- { // stable: highest score first
		for _, h := range hits {
			if h.score == n {
				out = append(out, h.f)
			}
		}
	}
	return out, nil
}

var wordRe = regexp.MustCompile(`[a-zA-Z0-9]{3,}`)

func searchWords(q string) []string {
	var out []string
	for _, w := range wordRe.FindAllString(strings.ToLower(q), 12) {
		out = append(out, w)
	}
	return out
}

// --- summaries -----------------------------------------------------------------

type Summary struct {
	ConversationID int64  `json:"conversationId"`
	Title          string `json:"title"`
	Summary        string `json:"summary"`
	CreatedAt      string `json:"createdAt"`
}

func (s *store) addSummary(ctx context.Context, conv int64, text string, through int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO conversation_summaries (conversation_id, summary, through_message_id) VALUES (?,?,?)`,
		conv, text, through)
	return err
}

// summarizedThrough is the last message id already folded into a summary.
func (s *store) summarizedThrough(ctx context.Context, conv int64) (int64, error) {
	var n sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(through_message_id) FROM conversation_summaries WHERE conversation_id = ?`, conv).Scan(&n)
	return n.Int64, err
}

func (s *store) scanSummaries(ctx context.Context, q string, args ...any) ([]Summary, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Summary
	for rows.Next() {
		var x Summary
		if err := rows.Scan(&x.ConversationID, &x.Title, &x.Summary, &x.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

const summaryCols = `s.conversation_id, c.title, s.summary, s.created_at
	FROM conversation_summaries s JOIN advisor_conversations c ON c.id = s.conversation_id`

// recentSummaries returns the n newest summaries across conversations.
func (s *store) recentSummaries(ctx context.Context, n int) ([]Summary, error) {
	return s.scanSummaries(ctx, `SELECT `+summaryCols+` ORDER BY s.id DESC LIMIT ?`, n)
}

// conversationSummaries returns one conversation's summaries, oldest first.
func (s *store) conversationSummaries(ctx context.Context, conv int64) ([]Summary, error) {
	return s.scanSummaries(ctx, `SELECT `+summaryCols+` WHERE s.conversation_id = ? ORDER BY s.id`, conv)
}

// matchingSummaries full-text searches summaries older than the n most recent.
func (s *store) matchingSummaries(ctx context.Context, query string, skipRecent, n int) ([]Summary, error) {
	words := searchWords(query)
	if len(words) == 0 {
		return nil, nil
	}
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = `"` + w + `"` // quoted terms: FTS5 syntax can't be injected
	}
	return s.scanSummaries(ctx, `SELECT `+summaryCols+`
		JOIN conversation_summaries_fts f ON f.rowid = s.id
		WHERE conversation_summaries_fts MATCH ?
		  AND s.id NOT IN (SELECT id FROM conversation_summaries ORDER BY id DESC LIMIT ?)
		ORDER BY f.rank LIMIT ?`, strings.Join(quoted, " OR "), skipRecent, n)
}

// dueForSummary lists conversations with unsummarized messages that are either
// idle for idleMin minutes or have at least maxMsgs unsummarized messages.
func (s *store) dueForSummary(ctx context.Context, idleMin, maxMsgs int) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.conversation_id FROM advisor_messages m
		 WHERE m.id > COALESCE((SELECT MAX(through_message_id) FROM conversation_summaries s
		                         WHERE s.conversation_id = m.conversation_id), 0)
		 GROUP BY m.conversation_id
		HAVING MAX(m.created_at) < strftime('%Y-%m-%dT%H:%M:%fZ','now', ?) OR COUNT(*) >= ?`,
		"-"+itoa(int64(idleMin))+" minutes", maxMsgs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// --- settings --------------------------------------------------------------------

type Settings struct {
	SonnetFallback bool `json:"sonnetFallback"`
	WebSearch      bool `json:"webSearch"`
}

func (s *store) settings(ctx context.Context) (Settings, error) {
	var st Settings
	err := s.db.QueryRowContext(ctx, `SELECT sonnet_fallback, web_search FROM advisor_settings WHERE id = 1`).
		Scan(&st.SonnetFallback, &st.WebSearch)
	return st, err
}

func (s *store) saveSettings(ctx context.Context, st Settings) error {
	_, err := s.db.ExecContext(ctx, `UPDATE advisor_settings SET sonnet_fallback = ?, web_search = ?, updated_at = `+now+` WHERE id = 1`,
		st.SonnetFallback, st.WebSearch)
	return err
}

// --- planning inputs ---------------------------------------------------------------

func (s *store) labels(ctx context.Context) (map[string]label, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT account_ref, purpose, earmarked, account_type, tax_treatment FROM account_labels`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]label{}
	for rows.Next() {
		var l label
		if err := rows.Scan(&l.Ref, &l.Purpose, &l.Earmarked, &l.AccountType, &l.TaxTreatment); err != nil {
			return nil, err
		}
		out[l.Ref] = l
	}
	return out, rows.Err()
}

func (s *store) saveLabel(ctx context.Context, l label) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO account_labels (account_ref, purpose, earmarked, account_type, tax_treatment)
		VALUES (?,?,?,?,?) ON CONFLICT(account_ref) DO UPDATE SET purpose = excluded.purpose, earmarked = excluded.earmarked,
		account_type = excluded.account_type, tax_treatment = excluded.tax_treatment, updated_at = `+now,
		l.Ref, strings.TrimSpace(l.Purpose), l.Earmarked, l.AccountType, l.TaxTreatment)
	return err
}

func (s *store) targets(ctx context.Context) ([]target, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, account_ref, key, target_bp FROM target_allocations ORDER BY account_ref, key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []target{}
	for rows.Next() {
		var t target
		if err := rows.Scan(&t.ID, &t.AccountRef, &t.Key, &t.TargetBP); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *store) saveTarget(ctx context.Context, t target) error {
	if t.ID > 0 {
		_, err := s.db.ExecContext(ctx, `UPDATE target_allocations SET account_ref = ?, key = ?, target_bp = ? WHERE id = ?`,
			t.AccountRef, t.Key, t.TargetBP, t.ID)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO target_allocations (account_ref, key, target_bp) VALUES (?,?,?)
		ON CONFLICT(account_ref, key) DO UPDATE SET target_bp = excluded.target_bp`, t.AccountRef, t.Key, t.TargetBP)
	return err
}

func (s *store) goals(ctx context.Context) ([]goal, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, target_cents, target_date, account_ref, priority, current_cents, notes, created_at
		FROM goals ORDER BY priority, target_date`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []goal{}
	for rows.Next() {
		var g goal
		var cur sql.NullInt64
		if err := rows.Scan(&g.ID, &g.Name, &g.TargetCents, &g.TargetDate, &g.AccountRef, &g.Priority, &cur, &g.Notes, &g.CreatedAt); err != nil {
			return nil, err
		}
		if cur.Valid {
			g.CurrentCents = &cur.Int64
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *store) saveGoal(ctx context.Context, g goal) error {
	var cur any
	if g.CurrentCents != nil {
		cur = *g.CurrentCents
	}
	if g.ID > 0 {
		_, err := s.db.ExecContext(ctx, `UPDATE goals SET name=?, target_cents=?, target_date=?, account_ref=?, priority=?,
			current_cents=?, notes=?, updated_at=`+now+` WHERE id=?`,
			g.Name, g.TargetCents, g.TargetDate, g.AccountRef, g.Priority, cur, g.Notes, g.ID)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO goals (name, target_cents, target_date, account_ref, priority, current_cents, notes)
		VALUES (?,?,?,?,?,?,?)`, g.Name, g.TargetCents, g.TargetDate, g.AccountRef, g.Priority, cur, g.Notes)
	return err
}

func (s *store) incomes(ctx context.Context) ([]income, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, source, amount_cents, frequency, start_date, end_date, notes FROM income ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []income{}
	for rows.Next() {
		var i income
		if err := rows.Scan(&i.ID, &i.Source, &i.AmountCents, &i.Frequency, &i.StartDate, &i.EndDate, &i.Notes); err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

func (s *store) saveIncome(ctx context.Context, i income) error {
	if i.ID > 0 {
		_, err := s.db.ExecContext(ctx, `UPDATE income SET source=?, amount_cents=?, frequency=?, start_date=?, end_date=?, notes=?,
			updated_at=`+now+` WHERE id=?`, i.Source, i.AmountCents, i.Frequency, i.StartDate, i.EndDate, i.Notes, i.ID)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO income (source, amount_cents, frequency, start_date, end_date, notes) VALUES (?,?,?,?,?,?)`,
		i.Source, i.AmountCents, i.Frequency, i.StartDate, i.EndDate, i.Notes)
	return err
}

// deleteRow deletes by id from one of the planning tables (fixed allowlist).
func (s *store) deleteRow(ctx context.Context, table string, id int64) error {
	switch table {
	case "income", "goals", "target_allocations":
	default:
		return errors.New("bad table")
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM `+table+` WHERE id = ?`, id)
	return err
}

// trend returns net-worth snapshots from the last `days` days, oldest first.
func (s *store) trend(ctx context.Context, days int) ([]trendPoint, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT captured_at, total_cents FROM nw_snapshots
		WHERE captured_at >= strftime('%Y-%m-%dT%H:%M:%fZ','now', ?) ORDER BY captured_at`, "-"+itoa(int64(days))+" days")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []trendPoint
	for rows.Next() {
		var p trendPoint
		if err := rows.Scan(&p.At, &p.TotalCents); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
