package networth

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message/mail"

	"nexus/internal/audit"
	"nexus/internal/crypto"
)

type bankMailSettings struct {
	Enabled            bool   `json:"enabled"`
	IMAPHost           string `json:"imapHost"`
	IMAPPort           int    `json:"imapPort"`
	Username           string `json:"username"`
	Password           string `json:"password,omitempty"`
	Folder             string `json:"folder"`
	TargetBalanceLabel string `json:"targetBalanceLabel"`
	OpeningBalance     string `json:"openingBalance"`
	AmountRegex        string `json:"amountRegex"`
	LastUID            int64  `json:"lastUid"`
	LastSyncAt         string `json:"lastSyncAt"`
}

type bankMail struct {
	db     *sql.DB
	store  *store
	cipher *crypto.Cipher
	audit  *audit.Logger
}

func newBankMail(db *sql.DB, cipher *crypto.Cipher, audit *audit.Logger) *bankMail {
	return &bankMail{db: db, store: &store{db: db}, cipher: cipher, audit: audit}
}

func (m *Module) handleBankMailSettings(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), reqTimeout)
	defer cancel()
	settings, err := m.mail.settings(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not load bank mail settings"})
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func (m *Module) handleSaveBankMailSettings(w http.ResponseWriter, r *http.Request) {
	var body bankMailSettings
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), reqTimeout)
	defer cancel()
	if err := m.mail.saveSettings(ctx, body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	m.audit.LogEvent(ctx, audit.EventStateChange, "bank mail settings updated")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (m *Module) handleRunBankMailSync(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	if err := m.mail.sync(ctx); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (m *bankMail) settings(ctx context.Context) (bankMailSettings, error) {
	var out bankMailSettings
	var enabled int
	var openingBalance int64
	var passwordEnc sql.NullString
	err := m.db.QueryRowContext(ctx, `
		SELECT enabled, imap_host, imap_port, username, folder, target_balance_label,
		       opening_balance_cents, amount_regex, password_enc, last_uid, last_sync_at
		  FROM bank_mail_settings WHERE id = 1`,
	).Scan(&enabled, &out.IMAPHost, &out.IMAPPort, &out.Username, &out.Folder, &out.TargetBalanceLabel,
		&openingBalance, &out.AmountRegex, &passwordEnc, &out.LastUID, &out.LastSyncAt)
	if err == sql.ErrNoRows {
		return bankMailSettings{
			IMAPHost:           "imap.mail.me.com",
			IMAPPort:           993,
			Folder:             "PNC",
			TargetBalanceLabel: "PNC Checking",
			OpeningBalance:     "0.00",
		}, nil
	}
	if err != nil {
		return bankMailSettings{}, err
	}
	out.Enabled = enabled == 1
	out.OpeningBalance = formatMoney(openingBalance)
	if passwordEnc.Valid && passwordEnc.String != "" {
		if plain, err := m.cipher.DecryptString(passwordEnc.String); err == nil {
			out.Password = plain
		}
	}
	if out.IMAPHost == "" {
		out.IMAPHost = "imap.mail.me.com"
	}
	if out.IMAPPort == 0 {
		out.IMAPPort = 993
	}
	if out.Folder == "" {
		out.Folder = "PNC"
	}
	if out.TargetBalanceLabel == "" {
		out.TargetBalanceLabel = "PNC Checking"
	}
	return out, nil
}

func (m *bankMail) saveSettings(ctx context.Context, s bankMailSettings) error {
	openingBalance, err := parseCents(s.OpeningBalance)
	if err != nil {
		return fmt.Errorf("opening balance: %w", err)
	}
	passwordEnc := ""
	if strings.TrimSpace(s.Password) != "" {
		enc, err := m.cipher.EncryptString(strings.TrimSpace(s.Password))
		if err != nil {
			return err
		}
		passwordEnc = enc
	}
	_, err = m.db.ExecContext(ctx, `
		INSERT INTO bank_mail_settings
			(id, enabled, imap_host, imap_port, username, folder, target_balance_label,
			 opening_balance_cents, amount_regex, password_enc, last_uid, last_sync_at, created_at, updated_at)
		VALUES
			(1, ?, ?, ?, ?, ?, ?, ?, ?, ?, COALESCE((SELECT last_uid FROM bank_mail_settings WHERE id = 1), 0), COALESCE((SELECT last_sync_at FROM bank_mail_settings WHERE id = 1), ''),
			 strftime('%Y-%m-%dT%H:%M:%fZ','now'), strftime('%Y-%m-%dT%H:%M:%fZ','now'))
		ON CONFLICT(id) DO UPDATE SET
			enabled=excluded.enabled,
			imap_host=excluded.imap_host,
			imap_port=excluded.imap_port,
			username=excluded.username,
			folder=excluded.folder,
			target_balance_label=excluded.target_balance_label,
			opening_balance_cents=excluded.opening_balance_cents,
			amount_regex=excluded.amount_regex,
			password_enc=excluded.password_enc,
			updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')`,
		s.Enabled, s.IMAPHost, s.IMAPPort, s.Username, s.Folder, s.TargetBalanceLabel, openingBalance, s.AmountRegex, passwordEnc)
	return err
}

func (m *bankMail) sync(ctx context.Context) error {
	s, err := m.settings(ctx)
	if err != nil {
		return err
	}
	if !s.Enabled || strings.TrimSpace(s.Username) == "" || strings.TrimSpace(s.Password) == "" {
		return nil
	}

	addr := net.JoinHostPort(s.IMAPHost, strconv.Itoa(s.IMAPPort))
	client, err := imapclient.DialTLS(addr, nil)
	if err != nil {
		return err
	}
	defer client.Close()

	if err := client.Login(s.Username, s.Password).Wait(); err != nil {
		return err
	}
	defer func() { _ = client.Logout().Wait() }()

	if _, err := client.Select(s.Folder, nil).Wait(); err != nil {
		return err
	}

	criteria := imap.SearchCriteria{}
	if s.LastUID > 0 {
		set := imap.UIDSet(nil)
		set.AddRange(imap.UID(s.LastUID+1), 0)
		criteria.UID = []imap.UIDSet{set}
	}
	search, err := client.UIDSearch(&criteria, nil).Wait()
	if err != nil {
		return err
	}
	uids := search.AllUIDs()
	if len(uids) == 0 {
		return nil
	}

	bodySection := &imap.FetchItemBodySection{}
	msgs, err := client.Fetch(imap.UIDSetNum(uids...), &imap.FetchOptions{
		UID:         true,
		Envelope:    true,
		BodySection: []*imap.FetchItemBodySection{bodySection},
	}).Collect()
	if err != nil {
		return err
	}

	maxUID := s.LastUID
	for _, msg := range msgs {
		if msg == nil {
			continue
		}
		if int64(msg.UID) > maxUID {
			maxUID = int64(msg.UID)
		}
		body := msg.FindBodySection(bodySection)
		if len(body) == 0 {
			continue
		}
		if err := m.applyMessage(ctx, s, int64(msg.UID), msg.Envelope, body); err != nil {
			m.audit.LogEvent(ctx, audit.EventStateChange, "bank mail skipped: "+err.Error())
		}
	}

	_, err = m.db.ExecContext(ctx, `
		UPDATE bank_mail_settings
		   SET last_uid=?, last_sync_at=strftime('%Y-%m-%dT%H:%M:%fZ','now'),
		       updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
		 WHERE id=1`, maxUID)
	return err
}

func (m *bankMail) applyMessage(ctx context.Context, s bankMailSettings, uid int64, env *imap.Envelope, body []byte) error {
	msgID := messageIDFromEnvelope(env)
	if msgID == "" {
		msgID = fmt.Sprintf("uid-%d", uid)
	}
	seen, err := m.messageSeen(ctx, msgID)
	if err != nil {
		return err
	}
	if seen {
		return nil
	}

	plain, subject, from, received, err := extractMail(body, env)
	if err != nil {
		return err
	}
	amountCents, direction, ok := inferAmount(plain, subject, s.AmountRegex)
	if !ok {
		return errors.New("could not find an amount in message")
	}
	if direction == 0 {
		direction = inferDirection(subject + "\n" + plain)
	}
	if direction == 0 {
		direction = -1
	}
	delta := amountCents * int64(direction)

	current, ok, err := m.store.balanceByLabel(ctx, s.TargetBalanceLabel)
	if err != nil {
		return err
	}
	if !ok {
		current = Balance{Label: s.TargetBalanceLabel, Kind: "cash"}
		if s.OpeningBalance != "" {
			if cents, err := parseCents(s.OpeningBalance); err == nil {
				current.AmountCents = cents
			}
		}
	}
	current.AmountCents += delta
	if current.Kind == "" {
		current.Kind = "cash"
	}
	if err := m.store.upsertBalance(ctx, current); err != nil {
		return err
	}
	if err := m.insertEvent(ctx, uid, msgID, from, subject, received, amountCents, direction, plain); err != nil {
		return err
	}
	m.audit.LogEvent(ctx, audit.EventStateChange,
		fmt.Sprintf("bank mail applied %s to %q", signedCents(delta), s.TargetBalanceLabel))
	return nil
}

func (m *bankMail) messageSeen(ctx context.Context, messageID string) (bool, error) {
	var n int
	err := m.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM bank_mail_events WHERE message_id = ?`, messageID).Scan(&n)
	return n > 0, err
}

func (m *bankMail) insertEvent(ctx context.Context, uid int64, messageID, from, subject, received string, amountCents int64, direction int, raw string) error {
	_, err := m.db.ExecContext(ctx, `
		INSERT INTO bank_mail_events (message_uid, message_id, from_addr, subject, received_at, amount_cents, direction, raw_excerpt)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		uid, messageID, from, subject, received, amountCents, direction, truncate(raw, 512))
	return err
}

func extractMail(body []byte, env *imap.Envelope) (plain, subject, from, received string, err error) {
	mr, err := mail.CreateReader(bytes.NewReader(body))
	if err != nil {
		return "", "", "", "", err
	}
	defer mr.Close()

	subject = envSubject(env)
	from = envFrom(env)
	received = envDate(env)
	if subject == "" {
		if s, e := mr.Header.Subject(); e == nil {
			subject = s
		}
	}

	var text strings.Builder
	for {
		part, partErr := mr.NextPart()
		if partErr == io.EOF {
			break
		}
		if partErr != nil {
			return "", subject, from, received, partErr
		}
		if _, ok := part.Header.(*mail.InlineHeader); ok {
			b, readErr := io.ReadAll(part.Body)
			if readErr != nil {
				return "", subject, from, received, readErr
			}
			if text.Len() > 0 {
				text.WriteByte('\n')
			}
			text.Write(b)
		}
	}
	return text.String(), subject, from, received, nil
}

func inferAmount(plain, subject, re string) (cents int64, direction int, ok bool) {
	blob := subject + "\n" + plain
	pattern := re
	if pattern == "" {
		pattern = `(?i)([-+])?\$?\s*([0-9][0-9,]*(?:\.[0-9]{2})?)`
	}
	rex, err := regexp.Compile(pattern)
	if err != nil {
		return 0, 0, false
	}
	m := rex.FindStringSubmatch(blob)
	if m == nil {
		return 0, 0, false
	}
	if len(m) >= 3 {
		switch m[1] {
		case "-":
			direction = -1
		case "+":
			direction = 1
		}
		if cents, ok = moneyToCents(m[2]); ok {
			return cents, direction, true
		}
	}
	if len(m) >= 2 {
		if cents, ok = moneyToCents(m[len(m)-1]); ok {
			return cents, direction, true
		}
	}
	return 0, 0, false
}

func moneyToCents(s string) (int64, bool) {
	s = strings.ReplaceAll(strings.TrimSpace(s), ",", "")
	if s == "" {
		return 0, false
	}
	neg := false
	if strings.HasPrefix(s, "-") {
		neg = true
		s = strings.TrimPrefix(s, "-")
	}
	parts := strings.SplitN(s, ".", 2)
	whole, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, false
	}
	var frac int64
	if len(parts) == 2 {
		fracStr := parts[1]
		if len(fracStr) > 2 {
			fracStr = fracStr[:2]
		}
		for len(fracStr) < 2 {
			fracStr += "0"
		}
		frac, err = strconv.ParseInt(fracStr, 10, 64)
		if err != nil {
			return 0, false
		}
	}
	cents := whole*100 + frac
	if neg {
		cents = -cents
	}
	return cents, true
}

func inferDirection(text string) int {
	t := strings.ToLower(text)
	switch {
	case strings.Contains(t, "deposit"), strings.Contains(t, "credit"), strings.Contains(t, "refund"), strings.Contains(t, "payment received"):
		return 1
	case strings.Contains(t, "debit"), strings.Contains(t, "purchase"), strings.Contains(t, "withdraw"), strings.Contains(t, "payment"), strings.Contains(t, "charge"):
		return -1
	default:
		return 0
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func signedCents(cents int64) string {
	if cents >= 0 {
		return "+" + formatMoney(cents)
	}
	return "-" + formatMoney(-cents)
}

func messageIDFromEnvelope(env *imap.Envelope) string {
	if env == nil || env.MessageID == "" {
		return ""
	}
	return strings.TrimSpace(env.MessageID)
}

func envSubject(env *imap.Envelope) string {
	if env == nil {
		return ""
	}
	return strings.TrimSpace(env.Subject)
}

func envFrom(env *imap.Envelope) string {
	if env == nil || len(env.From) == 0 {
		return ""
	}
	var parts []string
	for _, a := range env.From {
		name := strings.TrimSpace(a.Name)
		addr := strings.TrimSpace(a.Mailbox + "@" + a.Host)
		if name != "" && addr != "@" {
			parts = append(parts, name+" <"+addr+">")
		} else if addr != "@" {
			parts = append(parts, addr)
		}
	}
	return strings.Join(parts, ", ")
}

func envDate(env *imap.Envelope) string {
	if env == nil || env.Date.IsZero() {
		return ""
	}
	return env.Date.Format(time.RFC3339)
}
