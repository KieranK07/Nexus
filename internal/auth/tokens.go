package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"io"
	"strings"
)

// randBytes returns n cryptographically-random bytes.
func randBytes(n int) ([]byte, error) {
	b := make([]byte, n)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return nil, err
	}
	return b, nil
}

// randToken returns a URL-safe base64 token with n bytes of entropy.
func randToken(n int) (string, error) {
	b, err := randBytes(n)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// hashToken returns the hex SHA-256 of a token, used as the at-rest session key
// so the raw cookie value is never stored.
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// constantTimeEqual compares two strings without leaking length-independent
// timing. Returns false unless both length and contents match.
func constantTimeEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// recoveryAlphabet is Crockford-ish base32 without padding (unambiguous chars).
var recoveryEncoding = base32.NewEncoding("0123456789ABCDEFGHJKMNPQRSTVWXYZ").WithPadding(base32.NoPadding)

// newRecoveryCode returns a high-entropy, human-transcribable recovery code in
// the form XXXXX-XXXXX-XXXXX-XXXXX (~100 bits from 15 random bytes).
func newRecoveryCode() (string, error) {
	b, err := randBytes(15)
	if err != nil {
		return "", err
	}
	raw := recoveryEncoding.EncodeToString(b) // 24 chars
	var groups []string
	for i := 0; i < len(raw); i += 5 {
		end := min(i+5, len(raw))
		groups = append(groups, raw[i:end])
	}
	return strings.Join(groups, "-"), nil
}

// normalizeRecoveryCode strips formatting so user input matches regardless of
// case, spaces, or dashes.
func normalizeRecoveryCode(s string) string {
	r := strings.NewReplacer("-", "", " ", "")
	return strings.ToUpper(r.Replace(strings.TrimSpace(s)))
}
