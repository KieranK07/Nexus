package auth

import (
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"nexus/internal/audit"
)

const setupTokenHeader = "X-Setup-Token"

// Mount registers the auth routes onto r (the server mounts this under /api/auth).
func (s *Service) Mount(r chi.Router) {
	r.Route("/auth", func(r chi.Router) {
		// Enrollment (self-gated: 404 unless setup token set AND no credential).
		r.Post("/register/begin", s.handleRegisterBegin)
		r.Post("/register/finish", s.handleRegisterFinish)
		// Login.
		r.Post("/login/begin", s.handleLoginBegin)
		r.Post("/login/finish", s.handleLoginFinish)
		// One-time recovery code.
		r.Post("/recover", s.handleRecover)
		// Auth status for the SPA.
		r.Get("/me", s.handleMe)
		// Logout requires a valid session and CSRF token.
		r.Group(func(r chi.Router) {
			r.Use(s.RequireSession)
			r.Use(s.RequireCSRF)
			r.Post("/logout", s.handleLogout)
		})
	})
}

// --- registration ---

func (s *Service) handleRegisterBegin(w http.ResponseWriter, r *http.Request) {
	open, err := s.registrationOpen(r)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	}
	// 404 when registration is closed (already enrolled, or setup disabled) or
	// the setup token is wrong — never reveal which.
	if !open || !s.validSetupToken(r.Header.Get(setupTokenHeader)) {
		notFound(w)
		return
	}

	handle, err := randBytes(32)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	}
	user := &webauthnUser{handle: handle}
	creation, sessionData, err := s.wa.BeginRegistration(user)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not begin registration")
		return
	}

	cid, err := randToken(32)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.ceremony.put(cid, sessionData, handle)
	s.setCeremonyCookie(w, cid)
	writeJSON(w, http.StatusOK, creation)
}

func (s *Service) handleRegisterFinish(w http.ResponseWriter, r *http.Request) {
	open, err := s.registrationOpen(r)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !open || !s.validSetupToken(r.Header.Get(setupTokenHeader)) {
		notFound(w)
		return
	}

	cid, err := r.Cookie(ceremonyCookie)
	if err != nil || cid.Value == "" {
		writeJSONError(w, http.StatusBadRequest, "no registration in progress")
		return
	}
	entry, ok := s.ceremony.take(cid.Value)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "registration expired; start again")
		return
	}

	user := &webauthnUser{handle: entry.handle}
	cred, err := s.wa.FinishRegistration(user, *entry.data, r)
	if err != nil {
		s.audit.Log(r.Context(), audit.Entry{Event: audit.EventAuthFailed, Detail: "register finish: " + err.Error(), IP: clientIP(r)})
		writeJSONError(w, http.StatusBadRequest, "registration verification failed")
		return
	}

	recovery, err := newRecoveryCode()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	}
	recoveryHash, err := hashRecovery(recovery)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if err := s.store.SaveEnrollment(r.Context(), entry.handle, cred, recoveryHash); err != nil {
		// Most likely a race where a credential now exists.
		writeJSONError(w, http.StatusConflict, "already enrolled")
		return
	}

	if _, err := s.issueSession(r.Context(), w); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not start session")
		return
	}
	s.audit.Log(r.Context(), audit.Entry{Event: audit.EventAuthRegister, Actor: ownerName, Detail: "passkey enrolled", IP: clientIP(r)})

	// The recovery code is shown exactly once; only its hash is stored.
	writeJSON(w, http.StatusOK, map[string]any{
		"recovery_code": recovery,
		"message":       "Passkey enrolled. Save this recovery code now — it will not be shown again.",
	})
}

// --- login ---

func (s *Service) handleLoginBegin(w http.ResponseWriter, r *http.Request) {
	user, err := s.store.LoadUser(r.Context())
	if errors.Is(err, ErrNoCredential) {
		notFound(w)
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	}
	assertion, sessionData, err := s.wa.BeginLogin(user)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not begin login")
		return
	}
	cid, err := randToken(32)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.ceremony.put(cid, sessionData, user.handle)
	s.setCeremonyCookie(w, cid)
	writeJSON(w, http.StatusOK, assertion)
}

func (s *Service) handleLoginFinish(w http.ResponseWriter, r *http.Request) {
	user, err := s.store.LoadUser(r.Context())
	if errors.Is(err, ErrNoCredential) {
		notFound(w)
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	}
	cid, err := r.Cookie(ceremonyCookie)
	if err != nil || cid.Value == "" {
		writeJSONError(w, http.StatusBadRequest, "no login in progress")
		return
	}
	entry, ok := s.ceremony.take(cid.Value)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "login expired; start again")
		return
	}

	cred, err := s.wa.FinishLogin(user, *entry.data, r)
	if err != nil {
		s.audit.Log(r.Context(), audit.Entry{Event: audit.EventAuthFailed, Detail: "login finish: " + err.Error(), IP: clientIP(r)})
		writeJSONError(w, http.StatusUnauthorized, "login verification failed")
		return
	}
	// Persist updated authenticator state (sign counter, backup flags).
	if err := s.store.UpdateCredential(r.Context(), cred); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if _, err := s.issueSession(r.Context(), w); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not start session")
		return
	}
	s.audit.Log(r.Context(), audit.Entry{Event: audit.EventAuthLogin, Actor: ownerName, Detail: "passkey login", IP: clientIP(r)})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --- recovery ---

// Recovery verification runs Argon2id at 64 MiB per attempt, and /recover is
// unauthenticated and reachable from the internet through the tunnel — so
// without a limit one cheap POST amplifies into arbitrary memory pressure.
// ponytail: one global token bucket, not per-IP. Nexus has exactly one user,
// and behind the tunnel every request presents the same source anyway, so
// per-IP buckets would add state without adding protection.
const (
	recoverBurst  = 5.0        // attempts available at once
	recoverRefill = 1.0 / 60.0 // tokens per second → one more attempt each minute
)

var recoverBucket = struct {
	mu     sync.Mutex
	tokens float64
	last   time.Time
}{tokens: recoverBurst}

// allowRecover consumes one token, reporting false when the caller has run out
// and should be turned away before any hashing happens.
func allowRecover(now time.Time) bool {
	recoverBucket.mu.Lock()
	defer recoverBucket.mu.Unlock()
	if !recoverBucket.last.IsZero() {
		recoverBucket.tokens = min(
			recoverBurst,
			recoverBucket.tokens+now.Sub(recoverBucket.last).Seconds()*recoverRefill,
		)
	}
	recoverBucket.last = now
	if recoverBucket.tokens < 1 {
		return false
	}
	recoverBucket.tokens--
	return true
}

func (s *Service) handleRecover(w http.ResponseWriter, r *http.Request) {
	if !allowRecover(time.Now()) {
		s.audit.Log(r.Context(), audit.Entry{Event: audit.EventAuthFailed, Detail: "recovery rate limited", IP: clientIP(r)})
		writeJSONError(w, http.StatusTooManyRequests, "too many recovery attempts; wait a minute")
		return
	}
	var body struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil || body.Code == "" {
		writeJSONError(w, http.StatusBadRequest, "missing recovery code")
		return
	}
	hash, used, err := s.store.RecoveryHash(r.Context())
	if errors.Is(err, ErrNoCredential) {
		notFound(w)
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	}
	// Always run the verification (even if already used) to avoid leaking state
	// via timing, then reject if used or mismatched with one generic error.
	ok, vErr := verifyRecovery(hash, body.Code)
	if vErr != nil || used || !ok {
		s.audit.Log(r.Context(), audit.Entry{Event: audit.EventAuthFailed, Detail: "recovery attempt", IP: clientIP(r)})
		writeJSONError(w, http.StatusUnauthorized, "invalid recovery code")
		return
	}
	if err := s.store.MarkRecoveryUsed(r.Context()); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if _, err := s.issueSession(r.Context(), w); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not start session")
		return
	}
	s.audit.Log(r.Context(), audit.Entry{Event: audit.EventAuthRecovery, Actor: ownerName, Detail: "recovery code redeemed", IP: clientIP(r)})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		// Don't promise passkey re-enrollment here: Settings has no such screen
		// yet, and following that advice after spending the code leaves the owner
		// locked out with no route back in but editing the database by hand.
		"message": "Signed in via recovery code, which is now spent. Your existing passkey still works — re-register the device that lost it before signing out.",
	})
}

// --- status / logout ---

func (s *Service) handleMe(w http.ResponseWriter, r *http.Request) {
	enrolled, err := s.store.HasCredential(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	}
	resp := map[string]any{"authenticated": false, "enrolled": enrolled}
	if sess, err := s.validateSession(r); err == nil {
		resp["authenticated"] = true
		resp["csrf"] = sess.CSRF
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Service) handleLogout(w http.ResponseWriter, r *http.Request) {
	s.clearSession(w, r)
	s.audit.Log(r.Context(), audit.Entry{Event: audit.EventAuthLogout, Actor: ownerName, Detail: "logout", IP: clientIP(r)})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --- helpers ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func notFound(w http.ResponseWriter) {
	writeJSONError(w, http.StatusNotFound, "not found")
}
