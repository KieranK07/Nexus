package auth

import (
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
)

// ownerName is the fixed display name for the single Nexus user. WebAuthn
// requires a name/displayName but Nexus has exactly one account, so it is not
// user-configurable.
const ownerName = "nexus-owner"

// webauthnUser implements webauthn.User for the single owner account.
type webauthnUser struct {
	handle []byte
	creds  []webauthn.Credential
}

func (u *webauthnUser) WebAuthnID() []byte                         { return u.handle }
func (u *webauthnUser) WebAuthnName() string                       { return ownerName }
func (u *webauthnUser) WebAuthnDisplayName() string                { return ownerName }
func (u *webauthnUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

// ceremony holds the transient WebAuthn SessionData (challenge etc.) between the
// begin and finish steps of a registration or login. It is keyed by a random
// ceremony id carried in a short-lived, SameSite=Strict cookie. Kept in memory
// (not the DB) so challenges are never persisted; a server restart mid-ceremony
// simply means restarting the ceremony.
type ceremonyStore struct {
	mu  sync.Mutex
	m   map[string]ceremonyEntry
	ttl time.Duration
}

type ceremonyEntry struct {
	data    *webauthn.SessionData
	handle  []byte // user handle minted at register/begin, bound through finish
	expires time.Time
}

func newCeremonyStore(ttl time.Duration) *ceremonyStore {
	return &ceremonyStore{m: map[string]ceremonyEntry{}, ttl: ttl}
}

func (c *ceremonyStore) put(id string, data *webauthn.SessionData, handle []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gcLocked()
	c.m[id] = ceremonyEntry{data: data, handle: handle, expires: time.Now().Add(c.ttl)}
}

// take returns and removes the ceremony entry (single use).
func (c *ceremonyStore) take(id string) (ceremonyEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[id]
	if ok {
		delete(c.m, id)
	}
	if ok && time.Now().After(e.expires) {
		return ceremonyEntry{}, false
	}
	return e, ok
}

func (c *ceremonyStore) gcLocked() {
	now := time.Now()
	for k, e := range c.m {
		if now.After(e.expires) {
			delete(c.m, k)
		}
	}
}
