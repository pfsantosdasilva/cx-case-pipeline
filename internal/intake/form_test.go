package intake

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pfsantosdasilva/cx-case-pipeline/internal/cases"
	"github.com/pfsantosdasilva/cx-case-pipeline/internal/ratelimit"
	"github.com/pfsantosdasilva/cx-case-pipeline/internal/store/memory"
)

type failLimiter struct{}

func (failLimiter) Allow(context.Context, string) (bool, time.Duration, error) {
	return false, 0, errors.New("dynamo down")
}

type formEnv struct {
	h    *FormHandler
	repo *memory.Repo
	q    *fakeQueue
}

func newFormEnv(limit int) *formEnv {
	e := &formEnv{repo: memory.New(), q: &fakeQueue{}}
	now := time.Unix(1_800_000_000, 0)
	e.h = &FormHandler{
		Repo: e.repo, Queue: e.q,
		Limiter: &ratelimit.Memory{Limit: limit, Window: 10 * time.Minute, Now: func() time.Time { return now }},
		Now:     func() time.Time { return now },
		Logger:  slog.New(slog.NewJSONHandler(io.Discard, nil)),
	}
	return e
}

const goodForm = `{"customer_email":"a@example.com","subject":"Hello","body":"Where is my order?"}`

func (e *formEnv) post(body string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/cases", strings.NewReader(body))
	req.RemoteAddr = "192.0.2.1:4000"
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func TestFormCreate(t *testing.T) {
	e := newFormEnv(5)
	rec := e.post(goodForm, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("code = %d, body %s", rec.Code, rec.Body)
	}
	m := decode(t, rec)
	id, _ := m["id"].(string)
	if m["status"] != "received" || id == "" || e.q.count() != 1 {
		t.Fatalf("resp %v enqueued %d", m, e.q.count())
	}
	c, err := e.repo.Get(context.Background(), id)
	if err != nil || c.Source != cases.SourceForm {
		t.Fatalf("case %+v err %v", c, err)
	}
	// Without a key every submit is a new case.
	if id2, _ := decode(t, e.post(goodForm, nil))["id"].(string); id2 == id {
		t.Fatal("same id without idempotency key")
	}
}

func TestFormIdempotencyKey(t *testing.T) {
	e := newFormEnv(5)
	retry := "retry-attempt-0001"
	h := map[string]string{HeaderIdempotencyKey: retry}
	r1 := e.post(goodForm, h)
	r2 := e.post(goodForm, h)
	if r1.Code != http.StatusCreated || r2.Code != http.StatusOK {
		t.Fatalf("codes %d %d", r1.Code, r2.Code)
	}
	if decode(t, r1)["id"] != decode(t, r2)["id"] {
		t.Fatal("ids differ for the same key")
	}
	// Another visitor with the same key gets its own case.
	r3 := e.post(goodForm, map[string]string{HeaderIdempotencyKey: retry, "CF-Connecting-IP": "198.51.100.7"})
	if r3.Code != http.StatusCreated || decode(t, r3)["id"] == decode(t, r1)["id"] {
		t.Fatalf("cross-visitor collision: %d", r3.Code)
	}
}

func TestFormRejections(t *testing.T) {
	big := `{"customer_email":"a@example.com","subject":"s","body":"` + strings.Repeat("a", MaxFormBodyBytes) + `"}`
	tests := []struct {
		name string
		body string
		hdr  map[string]string
		want int
	}{
		{name: "too large", body: big, want: 413},
		{name: "not json", body: `nope`, want: 400},
		{name: "unknown field", body: `{"customer_email":"a@example.com","subject":"s","body":"b","x":1}`, want: 400},
		{name: "trailing data", body: goodForm + `{}`, want: 400},
		{name: "missing email", body: `{"subject":"s","body":"b"}`, want: 400},
		{name: "bad email", body: `{"customer_email":"nope","subject":"s","body":"b"}`, want: 400},
		{name: "missing subject", body: `{"customer_email":"a@example.com","body":"b"}`, want: 400},
		{name: "missing body", body: `{"customer_email":"a@example.com","subject":"s"}`, want: 400},
		{name: "long subject", body: `{"customer_email":"a@example.com","body":"b","subject":"` + strings.Repeat("s", 201) + `"}`, want: 400},
		{name: "key too short", body: goodForm, hdr: map[string]string{HeaderIdempotencyKey: "short"}, want: 400},
		{name: "key bad chars", body: goodForm, hdr: map[string]string{HeaderIdempotencyKey: "abcdefgh!@#$"}, want: 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newFormEnv(5)
			rec := e.post(tt.body, tt.hdr)
			if rec.Code != tt.want {
				t.Fatalf("code = %d, want %d, body %s", rec.Code, tt.want, rec.Body)
			}
			if e.q.count() != 0 {
				t.Fatal("must not enqueue")
			}
			if _, ok := decode(t, rec)["error"]; !ok {
				t.Fatalf("no error shape: %s", rec.Body)
			}
		})
	}
}

func TestFormRateLimit(t *testing.T) {
	e := newFormEnv(2)
	for i := 0; i < 2; i++ {
		if rec := e.post(goodForm, nil); rec.Code != http.StatusCreated {
			t.Fatalf("post %d code %d", i, rec.Code)
		}
	}
	rec := e.post(goodForm, nil)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("code %d retry-after %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	// Another IP is unaffected.
	if rec := e.post(goodForm, map[string]string{"CF-Connecting-IP": "198.51.100.9"}); rec.Code != http.StatusCreated {
		t.Fatalf("other ip code %d", rec.Code)
	}
}

func TestFormFailures503(t *testing.T) {
	t.Run("limiter error fails closed", func(t *testing.T) {
		e := newFormEnv(5)
		e.h.Limiter = failLimiter{}
		rec := e.post(goodForm, nil)
		if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), "dynamo") {
			t.Fatalf("code %d body %s", rec.Code, rec.Body)
		}
		if e.q.count() != 0 {
			t.Fatal("must not enqueue")
		}
	})
	t.Run("enqueue error", func(t *testing.T) {
		e := newFormEnv(5)
		e.q.fail = errors.New("boom")
		if rec := e.post(goodForm, nil); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("code %d", rec.Code)
		}
	})
}

func TestClientIP(t *testing.T) {
	tests := []struct {
		name, remote, cf, want string
	}{
		{"cloudflare header wins", "10.0.0.1:1234", "203.0.113.5", "203.0.113.5"},
		{"ipv6 header", "10.0.0.1:1234", "2001:db8::1", "2001:db8::1"},
		{"invalid header falls back", "10.0.0.1:1234", "not-an-ip", "10.0.0.1"},
		{"no header uses remote host", "192.0.2.9:80", "", "192.0.2.9"},
		{"remote without port", "192.0.2.9", "", "192.0.2.9"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", nil)
			r.RemoteAddr = tt.remote
			if tt.cf != "" {
				r.Header.Set("CF-Connecting-IP", tt.cf)
			}
			if got := ClientIP(r); got != tt.want {
				t.Fatalf("got %q want %q", got, tt.want)
			}
		})
	}
}

type recordLimiter struct{ keys []string }

func (l *recordLimiter) Allow(_ context.Context, key string) (bool, time.Duration, error) {
	l.keys = append(l.keys, key)
	return true, 0, nil
}

func TestClientKey(t *testing.T) {
	salt := []byte("test-salt")
	key := func(remote, cf string, s []byte) string {
		r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", nil)
		r.RemoteAddr = remote
		if cf != "" {
			r.Header.Set("CF-Connecting-IP", cf)
		}
		return ClientKey(r, s)
	}
	tests := []struct {
		name string
		a, b string
		sa   []byte
		sb   []byte
		same bool
	}{
		{"same ipv4", "198.51.100.7", "198.51.100.7", salt, salt, true},
		{"different ipv4", "198.51.100.7", "198.51.100.8", salt, salt, false},
		{"ipv6 same /64", "2001:db8:1:2::1", "2001:db8:1:2:ffff::9", salt, salt, true},
		{"ipv6 different /64", "2001:db8:1:2::1", "2001:db8:1:3::1", salt, salt, false},
		{"different salt", "198.51.100.7", "198.51.100.7", salt, []byte("other-salt"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ka, kb := key("10.0.0.1:1", tt.a, tt.sa), key("10.0.0.1:1", tt.b, tt.sb)
			if (ka == kb) != tt.same {
				t.Fatalf("a=%s b=%s same=%v want %v", ka, kb, ka == kb, tt.same)
			}
			if len(ka) != 32 || strings.Contains(ka, tt.a) {
				t.Fatalf("bad key %q", ka)
			}
		})
	}
	t.Run("cloudflare header vs remote addr", func(t *testing.T) {
		viaHeader := key("10.0.0.1:1", "198.51.100.7", salt)
		viaRemote := key("198.51.100.7:4000", "", salt)
		if viaHeader != viaRemote {
			t.Fatal("same address must give the same key")
		}
		if viaHeader == key("10.0.0.1:1", "", salt) {
			t.Fatal("header must win over RemoteAddr")
		}
	})
	t.Run("unparsable address still hashed", func(t *testing.T) {
		if k := key("garbage", "", salt); len(k) != 32 || strings.Contains(k, "garbage") {
			t.Fatalf("key %q", k)
		}
	})
}

func TestFormLimiterGetsClientKeyNotIP(t *testing.T) {
	e := newFormEnv(5)
	l := &recordLimiter{}
	e.h.Limiter = l
	e.h.ClientSalt = []byte("test-salt")
	if rec := e.post(goodForm, nil); rec.Code != http.StatusCreated {
		t.Fatalf("code %d", rec.Code)
	}
	if len(l.keys) != 1 || len(l.keys[0]) != 32 || strings.Contains(l.keys[0], "192.0.2.1") {
		t.Fatalf("limiter keys %v", l.keys)
	}
}

func newCappedEnv(visitorLimit, dailyCap int) *formEnv {
	e := newFormEnv(visitorLimit)
	now := time.Unix(1_800_000_000, 0)
	e.h.DailyCap = &ratelimit.Memory{Limit: dailyCap, Window: 24 * time.Hour, Now: func() time.Time { return now }}
	return e
}

func TestFormDailyCap(t *testing.T) {
	t.Run("cap reached answers 429 with Retry-After", func(t *testing.T) {
		e := newCappedEnv(10, 2)
		for i, ip := range []string{"198.51.100.1", "198.51.100.2"} {
			if rec := e.post(goodForm, map[string]string{"CF-Connecting-IP": ip}); rec.Code != http.StatusCreated {
				t.Fatalf("post %d code %d", i, rec.Code)
			}
		}
		rec := e.post(goodForm, map[string]string{"CF-Connecting-IP": "198.51.100.3"})
		if rec.Code != http.StatusTooManyRequests || errCode(t, rec) != "daily_limit" {
			t.Fatalf("code %d body %s", rec.Code, rec.Body)
		}
		secs, err := strconv.Atoi(rec.Header().Get("Retry-After"))
		if err != nil || secs < 1 || secs > 86401 {
			t.Fatalf("retry-after %q", rec.Header().Get("Retry-After"))
		}
		if e.q.count() != 2 {
			t.Fatalf("enqueued %d, want 2", e.q.count())
		}
	})
	t.Run("invalid bodies do not count", func(t *testing.T) {
		e := newCappedEnv(10, 1)
		for i := 0; i < 3; i++ {
			if rec := e.post(`{"subject":"s"}`, nil); rec.Code != http.StatusBadRequest {
				t.Fatalf("invalid code %d", rec.Code)
			}
		}
		if rec := e.post(goodForm, nil); rec.Code != http.StatusCreated {
			t.Fatalf("valid after invalid: %d", rec.Code)
		}
	})
	t.Run("per-visitor limit applies first and does not burn the cap", func(t *testing.T) {
		e := newCappedEnv(1, 2)
		if rec := e.post(goodForm, nil); rec.Code != http.StatusCreated {
			t.Fatalf("first %d", rec.Code)
		}
		rec := e.post(goodForm, nil)
		if rec.Code != http.StatusTooManyRequests || errCode(t, rec) != "rate_limited" {
			t.Fatalf("second %d %s", rec.Code, rec.Body)
		}
		// One cap slot is still free for another visitor.
		if rec := e.post(goodForm, map[string]string{"CF-Connecting-IP": "198.51.100.9"}); rec.Code != http.StatusCreated {
			t.Fatalf("other visitor %d", rec.Code)
		}
	})
	t.Run("cap store error fails closed", func(t *testing.T) {
		e := newCappedEnv(10, 2)
		e.h.DailyCap = failLimiter{}
		if rec := e.post(goodForm, nil); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("code %d", rec.Code)
		}
		if e.q.count() != 0 {
			t.Fatal("must not enqueue")
		}
	})
}

func errCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	m, _ := decode(t, rec)["error"].(map[string]any)
	code, _ := m["code"].(string)
	return code
}
