package auth

import (
	"context"
	"crypto/subtle"
	"net"
	"net/http"
	"strings"
)

type ctxKey int

const sessionCtxKey ctxKey = iota

// SessionFromContext returns the authenticated session, if any.
func SessionFromContext(ctx context.Context) (Session, bool) {
	sess, ok := ctx.Value(sessionCtxKey).(Session)
	return sess, ok
}

// RequireSession rejects requests without a valid session cookie with 401. On
// success the session is stored in the request context and sliding-refreshed.
func (s *Service) RequireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, err := s.validateSession(r)
		if err != nil {
			writeJSONError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		ctx := context.WithValue(r.Context(), sessionCtxKey, sess)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RequireCSRF enforces the synchronizer-token check on unsafe methods. Safe
// methods (GET/HEAD/OPTIONS) pass through. It must run after RequireSession so
// the session (and its CSRF token) is in context.
func (s *Service) RequireCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		sess, ok := SessionFromContext(r.Context())
		if !ok {
			writeJSONError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		got := r.Header.Get(csrfHeader)
		if got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(sess.CSRF)) != 1 {
			writeJSONError(w, http.StatusForbidden, "invalid CSRF token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireBearer authenticates requests with the action bearer token using a
// constant-time compare. It is wired for the Phase 7 read-only action endpoint;
// no route uses it yet. If no action token is configured, every request is
// rejected (fail closed).
func (s *Service) RequireBearer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := r.Header.Get("Authorization")
		// Require the "Bearer " scheme; a bare token is not accepted. Always run
		// the comparison (even when misconfigured/empty) so timing does not
		// reveal whether a token is set or how long it is.
		presented, hasPrefix := strings.CutPrefix(h, "Bearer ")
		expected := s.cfg.ActionToken
		ok := hasPrefix && expected != "" &&
			subtle.ConstantTimeCompare([]byte(presented), []byte(expected)) == 1
		if !ok {
			writeJSONError(w, http.StatusUnauthorized, "invalid or missing bearer token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// clientIP returns the best-effort client IP for audit logging. Behind the
// Cloudflare Tunnel the TCP peer is always loopback, so the real client IP is
// taken from CF-Connecting-IP — a header only the tunnel (the sole thing that
// can reach this loopback port) can set. Falls back to the TCP remote.
func clientIP(r *http.Request) string {
	if ip := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); ip != "" {
		return ip
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
