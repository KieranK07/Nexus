package auth

import (
	"context"
	"net/http"
	"time"
)

// issueSession creates a new session, persists it (storing only the token hash
// and the CSRF token), and sets the session + CSRF cookies on w. It returns the
// CSRF token so callers can also include it in a JSON body if desired.
func (s *Service) issueSession(ctx context.Context, w http.ResponseWriter) (string, error) {
	token, err := randToken(32)
	if err != nil {
		return "", err
	}
	csrf, err := randToken(32)
	if err != nil {
		return "", err
	}
	now := time.Now()
	sess := Session{
		ID:         hashToken(token),
		CSRF:       csrf,
		CreatedAt:  now,
		ExpiresAt:  now.Add(sessionIdleTTL),
		AbsExpires: now.Add(sessionAbsoluteTTL),
	}
	if err := s.store.CreateSession(ctx, sess); err != nil {
		return "", err
	}
	s.setCookie(w, sessionCookie, token, true, sessionAbsoluteTTL)
	s.setCookie(w, csrfCookie, csrf, false, sessionAbsoluteTTL)
	return csrf, nil
}

// validateSession resolves the request's session cookie to a live Session,
// applying sliding refresh. It returns ErrNoSession when absent/expired.
func (s *Service) validateSession(r *http.Request) (Session, error) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return Session{}, ErrNoSession
	}
	sess, err := s.store.GetSession(r.Context(), hashToken(c.Value))
	if err != nil {
		return Session{}, err
	}
	now := time.Now()
	if now.After(sess.ExpiresAt) || now.After(sess.AbsExpires) {
		// Expired: best-effort cleanup so it can't be reused.
		_ = s.store.DeleteSession(r.Context(), sess.ID)
		return Session{}, ErrNoSession
	}
	// Sliding refresh: extend idle expiry (capped by the absolute deadline) once
	// the session is close to timing out, to avoid a write on every request.
	if time.Until(sess.ExpiresAt) < sessionRefreshWhen {
		newExp := now.Add(sessionIdleTTL)
		if newExp.After(sess.AbsExpires) {
			newExp = sess.AbsExpires
		}
		if err := s.store.TouchSession(r.Context(), sess.ID, newExp); err == nil {
			sess.ExpiresAt = newExp
		}
	}
	return sess, nil
}

// clearSession deletes the current session (if any) and expires the cookies.
func (s *Service) clearSession(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil && c.Value != "" {
		_ = s.store.DeleteSession(r.Context(), hashToken(c.Value))
	}
	s.expireCookie(w, sessionCookie, true)
	s.expireCookie(w, csrfCookie, false)
}

func (s *Service) setCookie(w http.ResponseWriter, name, value string, httpOnly bool, maxAge time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   int(maxAge.Seconds()),
		HttpOnly: httpOnly,
		Secure:   s.secure,
		SameSite: http.SameSiteStrictMode,
	})
}

func (s *Service) expireCookie(w http.ResponseWriter, name string, httpOnly bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: httpOnly,
		Secure:   s.secure,
		SameSite: http.SameSiteStrictMode,
	})
}

// setCeremonyCookie sets the short-lived ceremony id cookie (always HttpOnly).
func (s *Service) setCeremonyCookie(w http.ResponseWriter, id string) {
	http.SetCookie(w, &http.Cookie{
		Name:     ceremonyCookie,
		Value:    id,
		Path:     "/",
		MaxAge:   int(ceremonyTTL.Seconds()),
		HttpOnly: true,
		Secure:   s.secure,
		SameSite: http.SameSiteStrictMode,
	})
}
