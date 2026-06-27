package smartthings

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
)

// SmartThings OAuth endpoints. The token endpoint lives on auth-global; client
// credentials go in the Authorization header (Basic), which SmartThings expects.
var endpoint = oauth2.Endpoint{
	AuthURL:   "https://api.smartthings.com/oauth/authorize",
	TokenURL:  "https://auth-global.api.smartthings.com/oauth/token",
	AuthStyle: oauth2.AuthStyleInHeader,
}

// Scopes: read device state/list + execute commands. Must be a subset of the
// scopes the OAuth-In SmartApp was created with (r:devices:*, w:devices:*,
// x:devices:*) — requesting a scope the app lacks makes SmartThings reject the
// authorize. r:devices:* already covers listing, so l:devices isn't needed.
var scopes = []string{"r:devices:*", "x:devices:*"}

// Deps are the SmartThings service dependencies.
type Deps struct {
	DB           *sql.DB
	Cipher       *crypto.Cipher
	Audit        *audit.Logger
	ClientID     string
	ClientSecret string
	RedirectURL  string // must match a redirect URI registered on the SmartApp
}

// Service owns the OAuth token manager and the Home device module.
type Service struct {
	mgr    *manager
	audit  *audit.Logger
	http   *http.Client
	states *stateStore
}

// New builds the SmartThings service. No network I/O; call Load afterwards.
func New(d Deps) (*Service, error) {
	if d.ClientID == "" || d.ClientSecret == "" {
		return nil, errors.New("smartthings: SMARTTHINGS_CLIENT_ID and SMARTTHINGS_CLIENT_SECRET are required")
	}
	if d.RedirectURL == "" {
		return nil, errors.New("smartthings: redirect URL is empty (set NEXUS_ORIGIN)")
	}
	cfg := &oauth2.Config{
		ClientID:     d.ClientID,
		ClientSecret: d.ClientSecret,
		RedirectURL:  d.RedirectURL,
		Scopes:       scopes,
		Endpoint:     endpoint,
	}
	repo := newSecretsRepo(d.DB, d.Cipher)
	return &Service{
		mgr:    newManager(cfg, repo, d.Audit),
		audit:  d.Audit,
		http:   &http.Client{Timeout: 15 * time.Second},
		states: newStateStore(10 * time.Minute),
	}, nil
}

// Load reads and decrypts any stored token at startup.
func (s *Service) Load(ctx context.Context) error { return s.mgr.load(ctx) }

// --- OAuthProvider: route mounting (see internal/server) ---

func (s *Service) MountProtected(r chi.Router) {
	r.Get("/oauth/smartthings/connect", s.handleConnect)
	r.Post("/oauth/smartthings/disconnect", s.handleDisconnect)
}

func (s *Service) MountPublic(r chi.Router) {
	r.Get("/oauth/smartthings/callback", s.handleCallback)
}

func (s *Service) handleConnect(w http.ResponseWriter, r *http.Request) {
	state, err := s.states.issue()
	if err != nil {
		http.Error(w, "could not start SmartThings connection", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, s.mgr.authURL(state), http.StatusFound)
}

func (s *Service) handleCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		http.Redirect(w, r, "/?smartthings=error", http.StatusFound)
		return
	}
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
		s.audit.LogEvent(ctx, audit.EventOAuthRevoked, "smartthings token exchange failed")
		http.Redirect(w, r, "/?smartthings=error", http.StatusFound)
		return
	}
	http.Redirect(w, r, "/?smartthings=connected", http.StatusFound)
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
