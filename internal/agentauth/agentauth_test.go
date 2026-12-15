package agentauth

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestHashVerify(t *testing.T) {
	h, err := Hash("s3cret")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "pbkdf2-sha256$100000$") || strings.Count(h, "$") != 3 {
		t.Fatalf("format: %q", h)
	}
	h2, _ := Hash("s3cret")
	if h == h2 {
		t.Fatal("salt must differ between hashes")
	}
	tests := []struct {
		name, encoded, pass string
		want                bool
	}{
		{"right", h, "s3cret", true},
		{"wrong", h, "s3cret ", false},
		{"empty", h, "", false},
		{"empty hash", "", "s3cret", false},
		{"wrong scheme", strings.Replace(h, "pbkdf2-sha256", "md5", 1), "s3cret", false},
		{"too few parts", "pbkdf2-sha256$1$aa", "s3cret", false},
		{"bad iterations", strings.Replace(h, "$100000$", "$abc$", 1), "s3cret", false},
		{"zero iterations", strings.Replace(h, "$100000$", "$0$", 1), "s3cret", false},
		{"huge iterations", strings.Replace(h, "$100000$", "$999999999$", 1), "s3cret", false},
		{"bad base64", "pbkdf2-sha256$1000$!!!$!!!", "s3cret", false},
		{"short salt", "pbkdf2-sha256$1000$AAAA$AAAAAAAAAAAAAAAAAAAAAA", "s3cret", false},
		{"short hash", "pbkdf2-sha256$1000$AAAAAAAAAAAAAAAAAAAAAA$AAAA", "s3cret", false},
		{"oversized password", h, strings.Repeat("a", 300), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Verify(tt.encoded, tt.pass); got != tt.want {
				t.Fatalf("Verify = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestHashRejectsBadLength(t *testing.T) {
	for _, p := range []string{"", strings.Repeat("a", 257)} {
		if _, err := Hash(p); err == nil {
			t.Fatalf("Hash(len %d) succeeded", len(p))
		}
	}
}

func TestSignParse(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	now := time.Unix(1_800_000_000, 0)
	good := Sign(key, "agent", "test-session", now.Add(time.Hour))
	tests := []struct {
		name, value string
		key         []byte
		now         time.Time
		ok          bool
	}{
		{"valid", good, key, now, true},
		{"expired", good, key, now.Add(2 * time.Hour), false},
		{"exactly expired", good, key, now.Add(time.Hour), false},
		{"wrong key", good, []byte("fedcba9876543210fedcba9876543210"), now, false},
		{"short key", good, []byte("short"), now, false},
		{"tampered payload", "x" + good, key, now, false},
		{"tampered mac", good + "x", key, now, false},
		{"no dot", strings.ReplaceAll(good, ".", ""), key, now, false},
		{"empty", "", key, now, false},
		{"bad base64", "!!!.!!!", key, now, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			user, sid, ok := Parse(tt.key, tt.value, tt.now)
			if ok != tt.ok || (ok && (user != "agent" || sid != "test-session")) {
				t.Fatalf("Parse = %q, %q, %v; want ok=%v", user, sid, ok, tt.ok)
			}
		})
	}
}

func TestMemoryStore(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)
	m := &MemoryStore{}
	if ok, _ := m.Exists(ctx, "test-session", now); ok {
		t.Fatal("unknown session exists")
	}
	_ = m.Put(ctx, "test-session", now.Add(time.Hour))
	if ok, _ := m.Exists(ctx, "test-session", now); !ok {
		t.Fatal("stored session missing")
	}
	if ok, _ := m.Exists(ctx, "test-session", now.Add(time.Hour)); ok {
		t.Fatal("expired session exists")
	}
	_ = m.Delete(ctx, "test-session")
	_ = m.Delete(ctx, "test-session") // idempotent
	if ok, _ := m.Exists(ctx, "test-session", now); ok {
		t.Fatal("deleted session exists")
	}
	a, _ := NewID()
	b, _ := NewID()
	if a == b || len(a) < 20 {
		t.Fatalf("ids %q %q", a, b)
	}
}
