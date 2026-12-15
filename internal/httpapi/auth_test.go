package httpapi

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/agentauth"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/ratelimit"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/store/memory"
)

const testSID = "test-session"

const testPassword = "correct horse battery"

var (
	testKey      = []byte("0123456789abcdef0123456789abcdef")
	hashOnce     sync.Once
	testHashVal  string
	fixedNow     = time.Unix(1_800_000_000, 0)
	discardLog   = slog.New(slog.NewJSONHandler(io.Discard, nil))
	sessionValue = agentauth.Sign(testKey, "agent", testSID, fixedNow.Add(time.Hour))
)

func testHash(t testing.TB) string {
	t.Helper()
	hashOnce.Do(func() {
		h, err := agentauth.Hash(testPassword)
		if err != nil {
			panic(err)
		}
		testHashVal = h
	})
	return testHashVal
}

// testSessions holds the session that sessionValue refers to.
func testSessions() agentauth.Store {
	m := &agentauth.MemoryStore{}
	_ = m.Put(context.Background(), testSID, fixedNow.Add(time.Hour))
	return m
}

func testAgent(t testing.TB) *AgentAuth {
	return &AgentAuth{
		Sessions: testSessions(),
		Username: "agent", PasswordHash: testHash(t), SessionKey: testKey,
		Limiter: &ratelimit.Memory{Limit: 5, Window: time.Minute, Now: func() time.Time { return fixedNow }},
		Now:     func() time.Time { return fixedNow },
	}
}

// newAuthed builds the API with a working agent login and adds a valid
// session cookie to every request, so handler tests need not log in.
func newAuthed(o Options) http.Handler {
	o.Agent = &AgentAuth{
		Username: "agent", PasswordHash: "x", SessionKey: testKey, Sessions: testSessions(),
		Now: func() time.Time { return fixedNow },
	}
	if o.Logger == nil {
		o.Logger = discardLog
	}
	h := New(o)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.AddCookie(&http.Cookie{Name: agentauth.CookieName, Value: sessionValue}) //nolint:gosec // test request cookie
		if r.Header.Get("Origin") == "" && r.Header.Get("Sec-Fetch-Site") == "" {
			r.Header.Set("Sec-Fetch-Site", "same-origin") // a browser's own request
		}
		h.ServeHTTP(w, r)
	})
}

func authAPI(agent *AgentAuth) http.Handler {
	return New(Options{Cases: memory.New(), Agent: agent, Logger: discardLog})
}

func do(h http.Handler, method, path string, hdr map[string]string, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), method, path, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func loginForm(user, pass string) string {
	return url.Values{"username": {user}, "password": {pass}}.Encode()
}

var formHdr = map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Sec-Fetch-Site": "same-origin"}

func withHdr(extra map[string]string) map[string]string {
	// only the content type: each case sets its own Origin/Sec-Fetch-Site
	m := map[string]string{"Content-Type": formHdr["Content-Type"]}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func TestRequireSession(t *testing.T) {
	h := authAPI(testAgent(t))
	expired := agentauth.Sign(testKey, "agent", testSID, fixedNow.Add(-time.Second))
	unknownSID := agentauth.Sign(testKey, "agent", "no-such-session", fixedNow.Add(time.Hour))
	wrongKey := agentauth.Sign([]byte("another-key-another-key-another-"), "agent", testSID, fixedNow.Add(time.Hour))
	tests := []struct {
		name, path, cookie string
		code               int
		location           string
	}{
		{"page no cookie", "/agent/", "", http.StatusFound, "/agent/login"},
		{"page tampered", "/agent/", sessionValue + "x", http.StatusFound, "/agent/login"},
		{"page expired", "/agent/", expired, http.StatusFound, "/agent/login"},
		{"page wrong key", "/agent/app.js", wrongKey, http.StatusFound, "/agent/login"},
		{"api unknown session", "/v1/agent/cases", unknownSID, http.StatusUnauthorized, ""},
		{"api no cookie", "/v1/agent/cases", "", http.StatusUnauthorized, ""},
		{"api tampered", "/v1/agent/cases", "x" + sessionValue, http.StatusUnauthorized, ""},
		{"api expired", "/v1/agent/cases", expired, http.StatusUnauthorized, ""},
		{"api valid", "/v1/agent/cases", sessionValue, http.StatusOK, ""},
		{"page valid", "/agent/", sessionValue, http.StatusOK, ""},
		{"login page public", "/agent/login", "", http.StatusOK, ""},
		{"style public", "/agent/style.css", "", http.StatusOK, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hdr := map[string]string{}
			if tt.cookie != "" {
				hdr["Cookie"] = agentauth.CookieName + "=" + tt.cookie
			}
			rec := do(h, http.MethodGet, tt.path, hdr, "")
			if rec.Code != tt.code {
				t.Fatalf("code = %d, want %d", rec.Code, tt.code)
			}
			if got := rec.Header().Get("Location"); got != tt.location {
				t.Fatalf("location = %q, want %q", got, tt.location)
			}
		})
	}
}

func TestAgentFailsClosedWhenNotConfigured(t *testing.T) {
	short := testAgent(t)
	short.SessionKey = []byte("short")
	noHash := testAgent(t)
	noHash.PasswordHash = ""
	for name, agent := range map[string]*AgentAuth{"nil": nil, "short key": short, "no hash": noHash} {
		t.Run(name, func(t *testing.T) {
			h := authAPI(agent)
			// Even a cookie signed with the configured key must not open anything.
			hdr := map[string]string{"Cookie": agentauth.CookieName + "=" + sessionValue}
			for _, p := range []string{"/agent/", "/v1/agent/cases", "/agent/login"} {
				if rec := do(h, http.MethodGet, p, hdr, ""); rec.Code != http.StatusServiceUnavailable {
					t.Fatalf("%s: code = %d, want 503", p, rec.Code)
				}
			}
			if rec := do(h, http.MethodPost, "/agent/login", formHdr, loginForm("agent", testPassword)); rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("login: code = %d, want 503", rec.Code)
			}
		})
	}
}

func TestLogin(t *testing.T) {
	tests := []struct {
		name, user, pass string
		hdr              map[string]string
		code             int
		cookie           bool
	}{
		{"ok", "agent", testPassword, map[string]string{"Sec-Fetch-Site": "same-origin"}, http.StatusSeeOther, true},
		{"no origin headers", "agent", testPassword, nil, http.StatusForbidden, false},
		{"same origin", "agent", testPassword, map[string]string{"Origin": "http://example.com"}, http.StatusSeeOther, true},
		{"wrong password", "agent", "nope", map[string]string{"Sec-Fetch-Site": "same-origin"}, http.StatusUnauthorized, false},
		{"wrong user", "root", testPassword, map[string]string{"Sec-Fetch-Site": "same-origin"}, http.StatusUnauthorized, false},
		{"empty", "", "", map[string]string{"Sec-Fetch-Site": "same-origin"}, http.StatusUnauthorized, false},
		{"cross origin", "agent", testPassword, map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden, false},
		{"origin null", "agent", testPassword, map[string]string{"Origin": "null"}, http.StatusForbidden, false},
		// A browser's own form POST under Referrer-Policy no-referrer.
		{"browser same origin, origin null", "agent", testPassword, map[string]string{"Origin": "null", "Sec-Fetch-Site": "same-origin"}, http.StatusSeeOther, true},
		{"browser typed", "agent", testPassword, map[string]string{"Sec-Fetch-Site": "none"}, http.StatusSeeOther, true},
		{"browser cross site", "agent", testPassword, map[string]string{"Origin": "null", "Sec-Fetch-Site": "cross-site"}, http.StatusForbidden, false},
		{"browser same site", "agent", testPassword, map[string]string{"Origin": "https://other.example.com", "Sec-Fetch-Site": "same-site"}, http.StatusForbidden, false},
		{"fetch site wins over matching origin", "agent", testPassword, map[string]string{"Origin": "http://example.com", "Sec-Fetch-Site": "cross-site"}, http.StatusForbidden, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := authAPI(testAgent(t))
			rec := do(h, http.MethodPost, "/agent/login", withHdr(tt.hdr), loginForm(tt.user, tt.pass))
			if rec.Code != tt.code {
				t.Fatalf("code = %d, want %d (%s)", rec.Code, tt.code, rec.Body)
			}
			cs := rec.Result().Cookies()
			if tt.cookie != (len(cs) == 1) {
				t.Fatalf("cookies = %v, want cookie=%v", cs, tt.cookie)
			}
			if tt.cookie {
				c := cs[0]
				user, _, ok := agentauth.Parse(testKey, c.Value, fixedNow)
				if c.Name != agentauth.CookieName || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || !ok || user != "agent" {
					t.Fatalf("bad cookie %+v (user=%q ok=%v)", c, user, ok)
				}
				if rec.Header().Get("Location") != "/agent/" {
					t.Fatalf("location = %q", rec.Header().Get("Location"))
				}
			}
			if tt.code == http.StatusUnauthorized {
				body := rec.Body.String()
				if !strings.Contains(body, "Invalid username or password.") {
					t.Fatalf("body = %s", body)
				}
			}
		})
	}
}

func TestLoginInsecureCookieForLocalHTTP(t *testing.T) {
	a := testAgent(t)
	a.InsecureCookie = true
	rec := do(authAPI(a), http.MethodPost, "/agent/login", formHdr, loginForm("agent", testPassword))
	cs := rec.Result().Cookies()
	if len(cs) != 1 || cs[0].Secure || !cs[0].HttpOnly {
		t.Fatalf("cookies = %+v", cs)
	}
}

func TestLoginRateLimit(t *testing.T) {
	h := authAPI(testAgent(t))
	for i := 0; i < 5; i++ {
		if rec := do(h, http.MethodPost, "/agent/login", formHdr, loginForm("agent", "bad")); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: code = %d", i, rec.Code)
		}
	}
	rec := do(h, http.MethodPost, "/agent/login", formHdr, loginForm("agent", testPassword))
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("code = %d retry-after = %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	// Another visitor is not affected.
	hdr := withHdr(map[string]string{"CF-Connecting-IP": "203.0.113.9", "Sec-Fetch-Site": "same-origin"})
	if rec := do(h, http.MethodPost, "/agent/login", hdr, loginForm("agent", testPassword)); rec.Code != http.StatusSeeOther {
		t.Fatalf("other visitor: code = %d", rec.Code)
	}
}

func TestLogout(t *testing.T) {
	h := authAPI(testAgent(t))
	rec := do(h, http.MethodPost, "/agent/logout", map[string]string{"Sec-Fetch-Site": "same-origin"}, "")
	cs := rec.Result().Cookies()
	if rec.Code != http.StatusSeeOther || len(cs) != 1 || cs[0].MaxAge >= 0 || cs[0].Value != "" {
		t.Fatalf("code = %d cookies = %+v", rec.Code, cs)
	}
	if rec := do(h, http.MethodPost, "/agent/logout", map[string]string{"Origin": "https://evil.example"}, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin logout: code = %d", rec.Code)
	}
}

func TestResolveCrossOriginRejected(t *testing.T) {
	h := newAuthed(Options{Cases: memory.New()})
	rec := do(h, http.MethodPost, "/v1/agent/cases/x/resolve", map[string]string{"Origin": "https://evil.example", "Content-Type": "application/json"}, `{"resolution":"x"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("code = %d", rec.Code)
	}
}

func TestResolvedByIgnoresHeader(t *testing.T) {
	req := func(email, session string) *http.Request {
		r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", nil)
		if email != "" {
			r.Header.Set("Cf-Access-Authenticated-User-Email", email)
		}
		if session != "" {
			r = r.WithContext(contextWithSession(r.Context(), session))
		}
		return r
	}
	tests := []struct{ name, email, session, want string }{
		{"header ignored", "a@example.com", "agent", "agent"},
		{"session user", "", "alice", "alice"},
		{"header without session", "a@example.com", "", "agent"},
		{"default", "", "", "agent"},
	}
	for _, tt := range tests {
		if got := resolvedBy(req(tt.email, tt.session)); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestSameOrigin(t *testing.T) {
	tests := []struct {
		name   string
		method string
		hdr    map[string]string
		want   bool
	}{
		{"get without headers", http.MethodGet, nil, true},
		{"post no headers", http.MethodPost, nil, false},
		{"post origin null only", http.MethodPost, map[string]string{"Origin": "null"}, false},
		{"origin null + same-origin", http.MethodPost, map[string]string{"Origin": "null", "Sec-Fetch-Site": "same-origin"}, true},
		{"none", http.MethodPost, map[string]string{"Sec-Fetch-Site": "none"}, true},
		{"cross-site", http.MethodPost, map[string]string{"Sec-Fetch-Site": "cross-site"}, false},
		{"same-site", http.MethodPost, map[string]string{"Sec-Fetch-Site": "same-site"}, false},
		{"origin match no fetch site", http.MethodPost, map[string]string{"Origin": "http://example.com"}, true},
		{"origin mismatch", http.MethodPost, map[string]string{"Origin": "https://evil.example"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequestWithContext(context.Background(), tt.method, "/agent/login", nil)
			for k, v := range tt.hdr {
				r.Header.Set(k, v)
			}
			if got := sameOrigin(r); got != tt.want {
				t.Fatalf("sameOrigin = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestLogoutRevokesSession(t *testing.T) {
	agent := testAgent(t)
	h := authAPI(agent)
	rec := do(h, http.MethodPost, "/agent/login", formHdr, loginForm("agent", testPassword))
	cs := rec.Result().Cookies()
	if rec.Code != http.StatusSeeOther || len(cs) != 1 {
		t.Fatalf("login: code = %d cookies = %v", rec.Code, cs)
	}
	cookie := map[string]string{"Cookie": agentauth.CookieName + "=" + cs[0].Value, "Sec-Fetch-Site": "same-origin"}
	if rec := do(h, http.MethodGet, "/v1/agent/cases", cookie, ""); rec.Code != http.StatusOK {
		t.Fatalf("before logout: code = %d", rec.Code)
	}
	if rec := do(h, http.MethodPost, "/agent/logout", cookie, ""); rec.Code != http.StatusSeeOther {
		t.Fatalf("logout: code = %d", rec.Code)
	}
	// the copied cookie is still correctly signed and unexpired, but revoked
	if rec := do(h, http.MethodGet, "/v1/agent/cases", cookie, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("api after logout: code = %d", rec.Code)
	}
	if rec := do(h, http.MethodGet, "/agent/", cookie, ""); rec.Code != http.StatusFound {
		t.Fatalf("page after logout: code = %d", rec.Code)
	}
}

type keyLimiter struct{ keys []string }

func (l *keyLimiter) Allow(_ context.Context, key string) (bool, time.Duration, error) {
	l.keys = append(l.keys, key)
	return true, 0, nil
}

func TestFailedLoginLogsNoUsernameOrIP(t *testing.T) {
	var buf bytes.Buffer
	a := testAgent(t)
	kl := &keyLimiter{}
	a.Limiter = kl
	a.ClientSalt = []byte("test-salt")
	h := New(Options{Cases: memory.New(), Agent: a, Logger: slog.New(slog.NewJSONHandler(&buf, nil))})
	hdr := withHdr(map[string]string{"CF-Connecting-IP": "203.0.113.77", "Sec-Fetch-Site": "same-origin"})
	rec := do(h, http.MethodPost, "/agent/login", hdr, loginForm("someone@example.test", "wrong-pass"))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("code = %d", rec.Code)
	}
	out := buf.String()
	for _, bad := range []string{"someone", "example.test", "203.0.113.77", "wrong-pass", `"ip"`, `"username":`} {
		if strings.Contains(out, bad) {
			t.Fatalf("log leaks %q: %s", bad, out)
		}
	}
	if !strings.Contains(out, `"client":"`) || !strings.Contains(out, `"username_len":20`) {
		t.Fatalf("log missing fields: %s", out)
	}
	if len(kl.keys) != 1 || len(kl.keys[0]) != 32 || strings.Contains(kl.keys[0], "203.0.113.77") {
		t.Fatalf("limiter keys %v", kl.keys)
	}
}
