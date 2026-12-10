// Package agentauth hashes support-agent passwords and signs session cookies.
// It uses only the standard library.
package agentauth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	scheme = "pbkdf2-sha256"
	// Iterations is the PBKDF2 work factor for new hashes. 100k takes ~150 ms
	// on a dev laptop; a 128 MB Lambda is slower, so it is the floor. Login is
	// rate limited. Old hashes keep their own count.
	Iterations = 100_000
	saltLen    = 16
	keyLen     = 32
	maxIter    = 1_000_000 // refuse absurd values from a tampered parameter
	maxPassLen = 256
)

// ErrPasswordLength is returned for an empty or oversized password.
var ErrPasswordLength = errors.New("password must be 1-256 bytes")

var b64 = base64.RawStdEncoding

// Hash returns "pbkdf2-sha256$<iter>$<b64 salt>$<b64 hash>" for password.
func Hash(password string) (string, error) {
	if n := len(password); n < 1 || n > maxPassLen {
		return "", ErrPasswordLength
	}
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("read salt: %w", err)
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, Iterations, keyLen)
	if err != nil {
		return "", fmt.Errorf("pbkdf2: %w", err)
	}
	return fmt.Sprintf("%s$%d$%s$%s", scheme, Iterations, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// Verify reports whether password matches the encoded hash. A malformed hash
// never matches.
func Verify(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != scheme || len(password) > maxPassLen {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < 1 || iter > maxIter {
		return false
	}
	salt, err := b64.DecodeString(parts[2])
	if err != nil || len(salt) < 8 {
		return false
	}
	want, err := b64.DecodeString(parts[3])
	if err != nil || len(want) < 16 || len(want) > 64 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iter, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}
