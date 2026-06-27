package google

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"
)

// stateStore holds short-lived, single-use OAuth `state` tokens. The state
// parameter is the CSRF defense for the authorization-code flow: it is minted
// when the user starts "Connect Google" and verified on the public callback
// (which cannot rely on the SameSite=Strict session cookie, since Google
// redirects the browser cross-site). Tokens are unguessable, expire, and are
// consumed on first use.
type stateStore struct {
	ttl time.Duration

	mu sync.Mutex
	m  map[string]time.Time // state token -> expiry
}

func newStateStore(ttl time.Duration) *stateStore {
	return &stateStore{ttl: ttl, m: map[string]time.Time{}}
}

// issue mints a fresh state token and records its expiry.
func (s *stateStore) issue() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	tok := base64.RawURLEncoding.EncodeToString(buf)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
	s.m[tok] = time.Now().Add(s.ttl)
	return tok, nil
}

// consume reports whether tok is a known, unexpired state token, deleting it so
// it cannot be replayed.
func (s *stateStore) consume(tok string) bool {
	if tok == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.m[tok]
	if !ok {
		return false
	}
	delete(s.m, tok)
	return time.Now().Before(exp)
}

// sweepLocked drops expired tokens. Caller holds mu.
func (s *stateStore) sweepLocked() {
	now := time.Now()
	for tok, exp := range s.m {
		if now.After(exp) {
			delete(s.m, tok)
		}
	}
}
