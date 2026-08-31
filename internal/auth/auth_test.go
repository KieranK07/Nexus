package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-webauthn/webauthn/webauthn"

	"nexus/internal/audit"
	"nexus/internal/db"
)

func newTestService(t *testing.T, setupToken, actionToken string) (*Service, *Store) {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	store := NewStore(database.DB)
	svc, err := NewService(Config{
		RPID:        "localhost",
		Origin:      "http://localhost:8765",
		DisplayName: "Nexus Test",
		SetupToken:  setupToken,
		ActionToken: actionToken,
	}, store, audit.New(database.DB))
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	return svc, store
}

// router builds a chi router mirroring the server's protected-group wiring.
func (s *Service) testRouter() chi.Router {
	r := chi.NewRouter()
	r.Route("/api", func(api chi.Router) {
		s.Mount(api)
		api.Group(func(pr chi.Router) {
			pr.Use(s.RequireSession)
			pr.Use(s.RequireCSRF)
			pr.Get("/status", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
			pr.Post("/status", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
		})
	})
	return r
}

func TestRegistrationGating(t *testing.T) {
	t.Run("no setup token configured -> 404", func(t *testing.T) {
		svc, _ := newTestService(t, "", "")
		r := svc.testRouter()
		req := httptest.NewRequest("POST", "/api/auth/register/begin", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("want 404, got %d", rec.Code)
		}
	})

	t.Run("wrong setup token -> 404", func(t *testing.T) {
		svc, _ := newTestService(t, "correct-token", "")
		r := svc.testRouter()
		req := httptest.NewRequest("POST", "/api/auth/register/begin", nil)
		req.Header.Set(setupTokenHeader, "wrong-token")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("want 404, got %d", rec.Code)
		}
	})

	t.Run("correct token, no credential -> 200 with options", func(t *testing.T) {
		svc, _ := newTestService(t, "correct-token", "")
		r := svc.testRouter()
		req := httptest.NewRequest("POST", "/api/auth/register/begin", nil)
		req.Header.Set(setupTokenHeader, "correct-token")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("want 200, got %d (%s)", rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if _, ok := body["publicKey"]; !ok {
			t.Fatalf("expected publicKey options, got %v", body)
		}
		// A ceremony cookie must be set to carry the challenge.
		if len(rec.Result().Cookies()) == 0 {
			t.Fatal("expected ceremony cookie")
		}
	})

	t.Run("after enrollment -> 404 (single credential)", func(t *testing.T) {
		svc, store := newTestService(t, "correct-token", "")
		// Simulate an existing credential.
		hash, _ := hashRecovery("ANY-CODE")
		if err := store.SaveEnrollment(context.Background(), []byte("handle"),
			&webauthn.Credential{ID: []byte("cred-id")}, hash); err != nil {
			t.Fatalf("save: %v", err)
		}
		r := svc.testRouter()
		req := httptest.NewRequest("POST", "/api/auth/register/begin", nil)
		req.Header.Set(setupTokenHeader, "correct-token")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("want 404 once enrolled, got %d", rec.Code)
		}
	})
}

func TestLoginBeginWithoutCredential(t *testing.T) {
	svc, _ := newTestService(t, "tok", "")
	r := svc.testRouter()
	req := httptest.NewRequest("POST", "/api/auth/login/begin", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("want 404 with no account, got %d", rec.Code)
	}
}

func TestProtectedRequiresSession(t *testing.T) {
	svc, _ := newTestService(t, "tok", "")
	r := svc.testRouter()
	req := httptest.NewRequest("GET", "/api/status", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("want 401 without session, got %d", rec.Code)
	}
}

func TestSessionAndCSRF(t *testing.T) {
	svc, _ := newTestService(t, "tok", "")
	r := svc.testRouter()

	// Issue a session directly and capture its cookies.
	w := httptest.NewRecorder()
	csrf, err := svc.issueSession(context.Background(), w)
	if err != nil {
		t.Fatalf("issue session: %v", err)
	}
	cookies := w.Result().Cookies()
	if csrf == "" {
		t.Fatal("expected csrf token")
	}

	withCookies := func(req *http.Request) {
		for _, c := range cookies {
			req.AddCookie(c)
		}
	}

	// GET with a valid session passes.
	req := httptest.NewRequest("GET", "/api/status", nil)
	withCookies(req)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET with session want 200, got %d", rec.Code)
	}

	// POST without CSRF header is rejected.
	req = httptest.NewRequest("POST", "/api/status", nil)
	withCookies(req)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST without CSRF want 403, got %d", rec.Code)
	}

	// POST with the correct CSRF header passes.
	req = httptest.NewRequest("POST", "/api/status", nil)
	withCookies(req)
	req.Header.Set(csrfHeader, csrf)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST with CSRF want 200, got %d", rec.Code)
	}
}

func TestBearerMiddleware(t *testing.T) {
	svc, _ := newTestService(t, "tok", "s3cret-action-token")
	h := svc.RequireBearer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(200)
	}))

	cases := []struct {
		name   string
		header string
		want   int
	}{
		{"missing", "", http.StatusUnauthorized},
		{"wrong", "Bearer nope", http.StatusUnauthorized},
		{"no prefix", "s3cret-action-token", http.StatusUnauthorized},
		{"correct", "Bearer s3cret-action-token", http.StatusOK},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/", nil)
			if c.header != "" {
				req.Header.Set("Authorization", c.header)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Fatalf("want %d, got %d", c.want, rec.Code)
			}
		})
	}
}

func TestBearerFailsClosedWithoutToken(t *testing.T) {
	svc, _ := newTestService(t, "tok", "") // no action token configured
	h := svc.RequireBearer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(200)
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer ")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("want 401 (fail closed), got %d", rec.Code)
	}
}

func TestRecoveryHashVerify(t *testing.T) {
	code, err := newRecoveryCode()
	if err != nil {
		t.Fatal(err)
	}
	hash, err := hashRecovery(code)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := verifyRecovery(hash, code)
	if err != nil || !ok {
		t.Fatalf("correct code should verify: ok=%v err=%v", ok, err)
	}
	// Case/format-insensitive match.
	if ok, _ := verifyRecovery(hash, "  "+code+" "); !ok {
		t.Fatal("whitespace-padded code should still verify")
	}
	if ok, _ := verifyRecovery(hash, "WRONG-CODE-HERE"); ok {
		t.Fatal("wrong code should not verify")
	}
}

// The recovery bucket is what stops an unauthenticated caller turning one POST
// into unbounded 64 MiB Argon2id hashing, so it gets a check: burst is finite,
// exhaustion actually denies, and time genuinely refills it.
func TestAllowRecoverThrottles(t *testing.T) {
	recoverBucket.tokens, recoverBucket.last = recoverBurst, time.Time{}

	base := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	for i := 0; i < int(recoverBurst); i++ {
		if !allowRecover(base) {
			t.Fatalf("attempt %d within the burst should be allowed", i+1)
		}
	}
	if allowRecover(base) {
		t.Fatal("burst exhausted: further attempts must be denied")
	}
	// A minute later exactly one attempt has refilled.
	if !allowRecover(base.Add(time.Minute)) {
		t.Fatal("one token should refill after a minute")
	}
	if allowRecover(base.Add(time.Minute)) {
		t.Fatal("only one token refills per minute")
	}
	// Refill is capped at the burst, not accrued forever while idle.
	if !allowRecover(base.Add(24 * time.Hour)) {
		t.Fatal("tokens should be available after a long idle period")
	}
	for i := 1; i < int(recoverBurst); i++ {
		allowRecover(base.Add(24 * time.Hour))
	}
	if allowRecover(base.Add(24 * time.Hour)) {
		t.Fatal("idle refill must cap at the burst, not accumulate")
	}
}
