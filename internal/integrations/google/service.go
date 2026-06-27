// Package google implements the Gmail and Calendar integrations behind a shared
// OAuth2 token manager. The refresh token is stored ENCRYPTED at rest (AES-256-
// GCM via internal/crypto) and refreshed concurrency-safely; tokens never appear
// in the audit log. Both modules degrade gracefully: when Google isn't connected
// the cards show a "Connect Google" state, and a slow/failing live call fails
// into the dashboard's skip+log path rather than hanging it.
package google

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/oauth2"

	"nexus/internal/audit"
	"nexus/internal/crypto"
	"nexus/internal/integrations"
)

// Least-privilege scopes, matching the OAuth client configuration.
//   - gmail.readonly  : list + read full messages (mailbox browser)
//   - gmail.compose   : create drafts
//   - gmail.send      : send mail (explicit user action in the UI, audited)
//   - calendar.events : read + write events
//   - calendar.readonly : enumerate the user's calendar list (the picker)
// Changing this set requires the owner to reconnect Google (re-consent).
const (
	scopeGmailReadonly    = "https://www.googleapis.com/auth/gmail.readonly"
	scopeGmailCompose     = "https://www.googleapis.com/auth/gmail.compose"
	scopeGmailSend        = "https://www.googleapis.com/auth/gmail.send"
	scopeCalendarEvents   = "https://www.googleapis.com/auth/calendar.events"
	scopeCalendarReadonly = "https://www.googleapis.com/auth/calendar.readonly"
)

// Google's OAuth endpoints (hardcoded to avoid pulling in the x/oauth2/google
// subpackage, which would shadow this package's name). Credentials are sent in
// the request body (AuthStyleInParams), as Google expects.
var googleEndpoint = oauth2.Endpoint{
	AuthURL:   "https://accounts.google.com/o/oauth2/auth",
	TokenURL:  "https://oauth2.googleapis.com/token",
	AuthStyle: oauth2.AuthStyleInParams,
}

// Deps are the dependencies needed to build the Google service.
type Deps struct {
	DB           *sql.DB
	Cipher       *crypto.Cipher
	Audit        *audit.Logger
	ClientID     string
	ClientSecret string
	RedirectURL  string // must equal a redirect URI registered on the OAuth client
}

// Service owns the OAuth token manager and the Gmail/Calendar modules.
type Service struct {
	mgr    *manager
	audit  *audit.Logger
	http   *http.Client
	states *stateStore
}

// New builds the Google service. It does not perform any network I/O; call Load
// afterwards to read any previously stored token.
func New(d Deps) (*Service, error) {
	if d.ClientID == "" || d.ClientSecret == "" {
		return nil, errors.New("google: GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET are required")
	}
	if d.RedirectURL == "" {
		return nil, errors.New("google: redirect URL is empty (set NEXUS_ORIGIN or GOOGLE_REDIRECT_URL)")
	}
	oauthCfg := &oauth2.Config{
		ClientID:     d.ClientID,
		ClientSecret: d.ClientSecret,
		RedirectURL:  d.RedirectURL,
		Scopes: []string{
			scopeGmailReadonly, scopeGmailCompose, scopeGmailSend,
			scopeCalendarEvents, scopeCalendarReadonly,
		},
		Endpoint:     googleEndpoint,
	}
	repo := newSecretsRepo(d.DB, d.Cipher)
	return &Service{
		mgr:    newManager(oauthCfg, repo, d.Audit),
		audit:  d.Audit,
		http:   &http.Client{}, // per-request deadlines come from the context
		states: newStateStore(10 * time.Minute),
	}, nil
}

// Load reads and decrypts any stored token at startup.
func (s *Service) Load(ctx context.Context) error { return s.mgr.load(ctx) }

// RegisterModules adds the Gmail and Calendar modules to the registry.
func (s *Service) RegisterModules(reg *integrations.Registry) {
	reg.Register(&gmailModule{svc: s})
	reg.Register(&calendarModule{svc: s})
}

// --- OAuthProvider: route mounting (see internal/server) ---

// MountProtected registers the session-protected OAuth actions. These sit behind
// the same session+CSRF gate as everything else under /api. connect is a GET so
// a top-level same-site navigation carries the session cookie (a fetch couldn't
// follow the cross-origin redirect to Google).
func (s *Service) MountProtected(r chi.Router) {
	r.Get("/oauth/google/connect", s.handleConnect)
	r.Post("/oauth/google/disconnect", s.handleDisconnect)
}

// MountPublic registers the OAuth callback. It MUST be public: Google redirects
// the browser to it cross-site, so the SameSite=Strict session cookie is not
// sent. It authenticates via the single-use, unguessable state token instead.
func (s *Service) MountPublic(r chi.Router) {
	r.Get("/oauth/google/callback", s.handleCallback)
}

func (s *Service) handleConnect(w http.ResponseWriter, r *http.Request) {
	state, err := s.states.issue()
	if err != nil {
		http.Error(w, "could not start Google connection", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, s.mgr.authURL(state), http.StatusFound)
}

func (s *Service) handleCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()

	// User declined consent (or Google reported an error) — back to the dashboard
	// with a hint, no token stored.
	if e := q.Get("error"); e != "" {
		http.Redirect(w, r, "/?google=error", http.StatusFound)
		return
	}

	// Validate the state token first (CSRF defense) before touching the code.
	if !s.states.consume(q.Get("state")) {
		http.Error(w, "invalid or expired OAuth state", http.StatusBadRequest)
		return
	}
	code := q.Get("code")
	if code == "" {
		http.Error(w, "missing authorization code", http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := s.mgr.exchange(ctx, code); err != nil {
		// exchange logs success via audit; on failure log the event (not the
		// token/code) and send the user back to reconnect.
		s.audit.LogEvent(ctx, audit.EventOAuthRevoked, "google token exchange failed")
		http.Redirect(w, r, "/?google=error", http.StatusFound)
		return
	}
	http.Redirect(w, r, "/?google=connected", http.StatusFound)
}

func (s *Service) handleDisconnect(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := s.mgr.disconnect(ctx); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not disconnect"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
