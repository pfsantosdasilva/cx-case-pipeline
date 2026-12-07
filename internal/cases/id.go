package cases

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"time"
)

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// IDLen is the length of every ID.
const IDLen = 26

// NewID returns a 26-character, lexicographically time-sortable ID: a 48-bit
// millisecond timestamp followed by 80 random bits, Crockford base32 encoded.
// rnd must be a cryptographic source (crypto/rand.Reader) in production.
func NewID(t time.Time, rnd io.Reader) (string, error) {
	var b [16]byte
	ms := uint64(t.UnixMilli()) //nolint:gosec // times before 1970 are not used
	for i := 0; i < 6; i++ {
		b[i] = byte((ms >> (8 * (5 - i))) & 0xff)
	}
	if _, err := io.ReadFull(rnd, b[6:]); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return encode(b), nil
}

// DeterministicID derives a stable ID from a source and an upstream
// reference, so the same webhook always maps to the same case. The hash
// input is length-prefixed to avoid ambiguity between the two parts.
func DeterministicID(source Source, ref string) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%d:%s:%s", len(source), source, ref)))
	var b [16]byte
	copy(b[:], h[:16])
	return encode(b)
}

// DeterministicEntryID returns a time-sortable history entry ID that is the
// same for the same (at, caseID, kind): the timestamp comes from at and the
// random part from a hash. A retried writer therefore hits ErrAlreadyExists
// instead of adding a second entry.
func DeterministicEntryID(at time.Time, caseID, kind string) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%d:%s:%s", len(caseID), caseID, kind)))
	id, err := NewID(at, bytes.NewReader(h[:10]))
	if err != nil { // unreachable: the reader always holds 10 bytes
		panic(err)
	}
	return id
}

func encode(b [16]byte) string {
	// 128 bits are encoded as 130 bits (two leading zero bits) = 26 symbols.
	out := make([]byte, IDLen)
	for i := range out {
		var v byte
		for k := 0; k < 5; k++ {
			bit := 5*i + k - 2 // index into the 128-bit value
			v <<= 1
			if bit >= 0 && b[bit/8]&(0x80>>(bit%8)) != 0 {
				v |= 1
			}
		}
		out[i] = crockford[v]
	}
	return string(out)
}

func validID(id string) bool {
	if len(id) != IDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		if !containsByte(crockford, id[i]) {
			return false
		}
	}
	return true
}

func containsByte(s string, c byte) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			return true
		}
	}
	return false
}

// ValidID reports whether id is a well-formed case or entry ID.
func ValidID(id string) bool { return validID(id) }
