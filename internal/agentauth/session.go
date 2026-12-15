package agentauth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"sync"
	"time"
)

// CookieName is the session cookie.
const CookieName = "cx_agent"

// SessionTTL is how long a login stays valid.
const SessionTTL = 8 * time.Hour

// MinKeyLen is the minimum session key length in bytes.
const MinKeyLen = 32

type payload struct {
	User string `json:"u"`
	SID  string `json:"s"`
	Exp  int64  `json:"e"`
}

// Store keeps the server-side session records that make logout revoke a
// cookie: a signed cookie is only honoured while its session ID is stored.
type Store interface {
	// Put records session id until exp.
	Put(ctx context.Context, id string, exp time.Time) error
	// Exists reports whether id is stored and not expired at now.
	Exists(ctx context.Context, id string, now time.Time) (bool, error)
	// Delete removes id; deleting an unknown ID is not an error.
	Delete(ctx context.Context, id string) error
}

// NewID returns a random session ID.
func NewID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return urlB64.EncodeToString(b), nil
}

// MemoryStore is an in-memory Store for tests and local use.
type MemoryStore struct {
	mu  sync.Mutex
	ids map[string]time.Time
}

var _ Store = (*MemoryStore)(nil)

// Put implements Store.
func (m *MemoryStore) Put(_ context.Context, id string, exp time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ids == nil {
		m.ids = map[string]time.Time{}
	}
	m.ids[id] = exp
	return nil
}

// Exists implements Store.
func (m *MemoryStore) Exists(_ context.Context, id string, now time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	exp, ok := m.ids[id]
	return ok && now.Before(exp), nil
}

// Delete implements Store.
func (m *MemoryStore) Delete(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.ids, id)
	return nil
}

var urlB64 = base64.RawURLEncoding

func mac(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

// Sign returns the cookie value base64(payload).base64(HMAC-SHA256) for user
// and session sid, valid until exp.
func Sign(key []byte, user, sid string, exp time.Time) string {
	b, _ := json.Marshal(payload{User: user, SID: sid, Exp: exp.Unix()})
	body := urlB64.EncodeToString(b)
	return body + "." + urlB64.EncodeToString(mac(key, body))
}

// Parse returns the user and session ID of a valid, unexpired cookie value.
// The caller must still check the session ID against a Store.
func Parse(key []byte, value string, now time.Time) (user, sid string, ok bool) {
	if len(key) < MinKeyLen {
		return "", "", false
	}
	body, sig, found := strings.Cut(value, ".")
	if !found {
		return "", "", false
	}
	got, err := urlB64.DecodeString(sig)
	if err != nil || !hmac.Equal(got, mac(key, body)) {
		return "", "", false
	}
	raw, err := urlB64.DecodeString(body)
	if err != nil {
		return "", "", false
	}
	var p payload
	if json.Unmarshal(raw, &p) != nil || p.User == "" || p.SID == "" || !now.Before(time.Unix(p.Exp, 0)) {
		return "", "", false
	}
	return p.User, p.SID, true
}
