// Package auth implements Nexus's authentication: WebAuthn passkey enrollment
// (gated, single credential), passkey login, one-time recovery code, cookie
// sessions with CSRF, and bearer-token middleware for the future read-only
// action endpoint.
package auth

import (
	"crypto/subtle"
	"net/http"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"nexus/internal/audit"
)

// Cookie names. The session cookie is HttpOnly; the CSRF cookie is readable by
// JS so the SPA can echo it in the X-CSRF-Token header (synchronizer pattern).
const (
	sessionCookie  = "nexus_session"
	csrfCookie     = "nexus_csrf"
	ceremonyCookie = "nexus_ceremony"

	csrfHeader = "X-CSRF-Token"
)

// Session lifetime: short idle TTL with sliding refresh, capped by a hard
// absolute lifetime.
const (
	sessionIdleTTL     = 30 * time.Minute
	sessionAbsoluteTTL = 12 * time.Hour
	sessionRefreshWhen = 15 * time.Minute // refresh once less than this remains
	ceremonyTTL        = 5 * time.Minute
)

// Config carries the auth-relevant settings derived from the app config.
type Config struct {
	RPID        string // WebAuthn relying-party id (effective domain)
	Origin      string // full origin, e.g. https://dash.example.com
	DisplayName string
	SetupToken  string // gates enrollment; empty disables registration
	ActionToken string // bearer for the Phase 7 action endpoint
}

// Service holds auth dependencies and is safe for concurrent use.
type Service struct {
	cfg      Config
	wa       *webauthn.WebAuthn
	store    *Store
	audit    *audit.Logger
	ceremony *ceremonyStore
	secure   bool // mark cookies Secure (true for https origins)
}

// NewService constructs the auth service. It returns an error if the WebAuthn
// relying-party configuration is invalid.
func NewService(cfg Config, store *Store, auditor *audit.Logger) (*Service, error) {
	wa, err := webauthn.New(&webauthn.Config{
		RPID:          cfg.RPID,
		RPDisplayName: cfg.DisplayName,
		RPOrigins:     []string{cfg.Origin},
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			// Passkey: require a discoverable (resident) credential and user
			// verification (biometric / PIN) on every ceremony.
			ResidentKey:      protocol.ResidentKeyRequirementRequired,
			UserVerification: protocol.VerificationRequired,
		},
		AttestationPreference: protocol.PreferNoAttestation,
	})
	if err != nil {
		return nil, err
	}
	return &Service{
		cfg:      cfg,
		wa:       wa,
		store:    store,
		audit:    auditor,
		ceremony: newCeremonyStore(ceremonyTTL),
		secure:   strings.HasPrefix(strings.ToLower(cfg.Origin), "https://"),
	}, nil
}

// registrationOpen reports whether enrollment is currently allowed: a setup
// token must be configured AND no credential may exist yet. Used to 404 the
// registration routes once a passkey is enrolled (or if setup is disabled).
func (s *Service) registrationOpen(r *http.Request) (bool, error) {
	if s.cfg.SetupToken == "" {
		return false, nil
	}
	has, err := s.store.HasCredential(r.Context())
	if err != nil {
		return false, err
	}
	return !has, nil
}

// validSetupToken constant-time compares the provided setup token.
func (s *Service) validSetupToken(got string) bool {
	if s.cfg.SetupToken == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.SetupToken)) == 1
}
