package agentauth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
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
	Exp  int64  `json:"e"`
}

var urlB64 = base64.RawURLEncoding

func mac(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

// Sign returns the cookie value base64(payload).base64(HMAC-SHA256) for user,
// valid until exp.
func Sign(key []byte, user string, exp time.Time) string {
	b, _ := json.Marshal(payload{User: user, Exp: exp.Unix()})
	body := urlB64.EncodeToString(b)
	return body + "." + urlB64.EncodeToString(mac(key, body))
}

// Parse returns the user of a valid, unexpired cookie value.
func Parse(key []byte, value string, now time.Time) (user string, ok bool) {
	if len(key) < MinKeyLen {
		return "", false
	}
	body, sig, found := strings.Cut(value, ".")
	if !found {
		return "", false
	}
	got, err := urlB64.DecodeString(sig)
	if err != nil || !hmac.Equal(got, mac(key, body)) {
		return "", false
	}
	raw, err := urlB64.DecodeString(body)
	if err != nil {
		return "", false
	}
	var p payload
	if json.Unmarshal(raw, &p) != nil || p.User == "" || !now.Before(time.Unix(p.Exp, 0)) {
		return "", false
	}
	return p.User, true
}
