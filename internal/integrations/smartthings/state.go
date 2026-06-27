package smartthings

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"
)

// stateStore holds short-lived, single-use OAuth `state` tokens — the CSRF
// defense for the authorization-code flow (the public callback can't rely on the
// SameSite=Strict session cookie, since SmartThings redirects the browser
// cross-site).
type stateStore struct {
	ttl time.Duration
	mu  sync.Mutex
	m   map[string]time.Time
}

func newStateStore(ttl time.Duration) *stateStore {
	return &stateStore{ttl: ttl, m: map[string]time.Time{}}
}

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

func (s *stateStore) sweepLocked() {
	now := time.Now()
	for tok, exp := range s.m {
		if now.After(exp) {
			delete(s.m, tok)
		}
	}
}
