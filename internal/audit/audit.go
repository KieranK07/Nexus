// Package audit provides an append-only audit log (fms-admin style). Every auth
// event, OAuth refresh, Claude call, and state change is recorded here. Rows are
// only ever inserted — never updated or deleted. Detail must never contain
// secrets (tokens, keys, raw refresh tokens).
package audit

import (
	"context"
	"database/sql"
	"log"
)

// Common event names. Use these constants so the event vocabulary stays stable.
const (
	EventAuthLogin       = "auth.login"
	EventAuthLogout      = "auth.logout"
	EventAuthFailed      = "auth.failed"
	EventAuthRegister    = "auth.register"
	EventAuthRecovery    = "auth.recovery"
	EventOAuthConnect    = "oauth.connect"
	EventOAuthDisconnect = "oauth.disconnect"
	EventOAuthRefresh    = "oauth.refresh"
	EventOAuthRevoked    = "oauth.revoked"
	EventClaudeCall      = "claude.call"
	EventActionAsk       = "action.ask"
	EventStateChange     = "state.change"
	EventServerStart     = "server.start"
	EventTerminalOpen    = "terminal.open"
)

// Logger writes audit entries. It is safe for concurrent use.
type Logger struct {
	db *sql.DB
}

// New returns a Logger backed by db.
func New(db *sql.DB) *Logger {
	return &Logger{db: db}
}

// Entry is one audit record. ID and Ts are assigned by the database.
type Entry struct {
	Event  string
	Actor  string // defaults to "system" when empty
	Detail string // JSON or free text — NEVER secrets
	IP     string
}

// Log appends an entry. It never blocks or panics the caller — an audit write
// must not break the underlying operation — but it also never silently drops an
// entry. On insert failure the full entry is re-emitted to stderr (best-effort
// delivery) so the record survives in the process log. Under the NSSM Windows
// service (Phase 8) stderr is redirected to the service log file, which is the
// practical durable sink on this box; that captures these fallbacks.
func (l *Logger) Log(ctx context.Context, e Entry) {
	if e.Actor == "" {
		e.Actor = "system"
	}
	_, err := l.db.ExecContext(ctx,
		`INSERT INTO audit_log (event, actor, detail, ip) VALUES (?, ?, ?, ?)`,
		e.Event, e.Actor, e.Detail, e.IP,
	)
	if err != nil {
		// Surface the failure AND the lost record so it is recoverable from the
		// log. The detail is owner-authored and must never contain secrets
		// (documented invariant), so it is safe to echo here.
		log.Printf("AUDIT-FALLBACK db write failed (%v) | event=%q actor=%q ip=%q detail=%q",
			err, e.Event, e.Actor, e.IP, e.Detail)
	}
}

// LogEvent is a convenience helper for the common case.
func (l *Logger) LogEvent(ctx context.Context, event, detail string) {
	l.Log(ctx, Entry{Event: event, Detail: detail})
}
