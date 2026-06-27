package crypto

import (
	"bytes"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(key)
	if err != nil {
		t.Fatal(err)
	}

	plaintext := []byte("refresh-token-very-secret")
	token, err := c.Encrypt(plaintext)
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Decrypt(token)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plaintext) {
		t.Fatalf("round trip mismatch: got %q want %q", got, plaintext)
	}
}

func TestWrongKeyFails(t *testing.T) {
	k1, _ := NewKey()
	k2, _ := NewKey()
	c1, _ := New(k1)
	c2, _ := New(k2)

	token, err := c1.EncryptString("secret")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c2.Decrypt(token); err == nil {
		t.Fatal("expected decryption with wrong key to fail")
	}
}

func TestNonceIsRandom(t *testing.T) {
	key, _ := NewKey()
	c, _ := New(key)
	a, _ := c.EncryptString("same")
	b, _ := c.EncryptString("same")
	if a == b {
		t.Fatal("expected distinct ciphertexts for identical plaintext (nonce reuse)")
	}
}

func TestInvalidKeyLength(t *testing.T) {
	if _, err := New([]byte("short")); err != ErrInvalidKey {
		t.Fatalf("expected ErrInvalidKey, got %v", err)
	}
}
