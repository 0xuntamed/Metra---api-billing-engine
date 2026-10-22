package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"strings"
)

// API keys look like "mtr_" followed by 32 random bytes in unpadded base64url.
// The key has 256 bits of entropy, so a plain SHA-256 is enough to store it
// safely and allows lookup by hash (FR-AUTH-01, ADR-0001).
const (
	keyScheme        = "mtr_"
	keySecretBytes   = 32
	keyLength        = len(keyScheme) + 43 // base64url of 32 bytes is 43 chars
	displayPrefixLen = 8
)

// GenerateKey returns a new random plain API key.
func GenerateKey() (string, error) {
	b := make([]byte, keySecretBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return keyScheme + base64.RawURLEncoding.EncodeToString(b), nil
}

// HashKey returns the stored form of a plain API key.
func HashKey(plain string) []byte {
	sum := sha256.Sum256([]byte(plain))
	return sum[:]
}

// wellFormed reports whether s has the shape of an API key. It lets the
// middleware reject garbage without a database round trip.
func wellFormed(s string) bool {
	if len(s) != keyLength || !strings.HasPrefix(s, keyScheme) {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(s[len(keyScheme):])
	return err == nil
}

// displayPrefix is the part of a key that is safe to store and show, so a
// person can tell their keys apart.
func displayPrefix(plain string) string {
	return plain[:displayPrefixLen]
}
