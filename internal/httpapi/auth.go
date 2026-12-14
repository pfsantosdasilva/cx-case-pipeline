package httpapi

import (
	"context"
	"crypto/subtle"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/agentauth"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/intake"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/ratelimit"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/web"
)

const (
	maxLoginBody = 4 << 10
	loginPath    = "/agent/login"
	homePath     = "/agent/"
)

// AgentAuth configures the support-agent login. When it is nil, or the hash or
// key is missing or too short, every agent route fails closed with 503.
type AgentAuth struct {
	Username     string
	PasswordHash string // pbkdf2-sha256$iter$salt$hash, see agentauth.Hash
	SessionKey   []byte // HMAC key, at least agentauth.MinKeyLen bytes
	// InsecureCookie drops the Secure flag so login works over local http.
	InsecureCookie bool
	// Limiter bounds login attempts per visitor.
	Limiter ratelimit.Limiter
	// ClientSalt keys intake.ClientKey (rate-limit key and log field).
	ClientSalt []byte
	Now        func() time.Time // default time.Now
}

func (c *AgentAuth) ready() bool {
	return c != nil && c.Username != "" && c.PasswordHash != "" && len(c.SessionKey) >= agentauth.MinKeyLen
}

func (c *AgentAuth) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

type ctxKey struct{}

func contextWithSession(ctx context.Context, user string) context.Context {
	return context.WithValue(ctx, ctxKey{}, user)
}

// sessionUser returns the username of the logged-in agent, if any.
func sessionUser(ctx context.Context) string {
	u, _ := ctx.Value(ctxKey{}).(string)
	return u
}

func notConfigured(w http.ResponseWriter) {
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "agent_login_not_configured"})
}

// require lets a request through only with a valid session cookie. Pages
// redirect to the login page, the API answers 401 JSON.
func (a *api) require(page bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfg := a.opts.Agent
		if !cfg.ready() {
			notConfigured(w)
			return
		}
		if !sameOrigin(r) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		if ck, err := r.Cookie(agentauth.CookieName); err == nil {
			if user, ok := agentauth.Parse(cfg.SessionKey, ck.Value, cfg.now()); ok {
				next.ServeHTTP(w, r.WithContext(contextWithSession(r.Context(), user)))
				return
			}
		}
		if page {
			http.Redirect(w, r, loginPath, http.StatusFound)
			return
		}
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
	})
}

// sameOrigin is the CSRF check for state-changing requests. Browsers that send
// Sec-Fetch-Site are trusted on it alone: our pages use Referrer-Policy
// no-referrer, under which a same-origin form POST carries "Origin: null", so
// the Origin header cannot tell our own login form from a forged one. Other
// clients fall back to the Origin host check. SameSite=Strict covers the rest.
func sameOrigin(r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		// same-site is another subdomain of the same domain: not us.
		return site == "same-origin" || site == "none"
	}
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	return err == nil && u.Host == r.Host
}

func (a *api) loginPage(w http.ResponseWriter, _ *http.Request) {
	if !a.opts.Agent.ready() {
		notConfigured(w)
		return
	}
	web.LoginPage(w, http.StatusOK, false)
}

func (a *api) login(w http.ResponseWriter, r *http.Request) {
	cfg := a.opts.Agent
	if !cfg.ready() {
		notConfigured(w)
		return
	}
	if !sameOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	client := intake.ClientKey(r, cfg.ClientSalt)
	if cfg.Limiter != nil {
		allowed, retry, err := cfg.Limiter.Allow(r.Context(), client)
		if err != nil {
			a.opts.Logger.Error("login rate limiter failed", "error", err.Error())
			notConfigured(w)
			return
		}
		if !allowed {
			secs := int(retry.Seconds()) + 1
			w.Header().Set("Retry-After", strconv.Itoa(secs))
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate_limited"})
			return
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxLoginBody)
	if err := r.ParseForm(); err != nil {
		badRequest(w, "invalid_form")
		return
	}
	user, pass := r.PostForm.Get("username"), r.PostForm.Get("password")
	// Always verify, so a wrong username costs the same as a wrong password.
	passOK := agentauth.Verify(cfg.PasswordHash, pass)
	userOK := subtle.ConstantTimeCompare([]byte(user), []byte(cfg.Username)) == 1
	if !passOK || !userOK {
		// Never log the password, the username or the raw IP (personal data).
		a.opts.Logger.Warn("agent login failed", "client", client, "username_len", len(user))
		web.LoginPage(w, http.StatusUnauthorized, true)
		return
	}
	exp := cfg.now().Add(agentauth.SessionTTL)
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure is only off for local http (AGENT_INSECURE_COOKIE)
		Name: agentauth.CookieName, Value: agentauth.Sign(cfg.SessionKey, cfg.Username, exp),
		Path: "/", Expires: exp, MaxAge: int(agentauth.SessionTTL.Seconds()),
		HttpOnly: true, Secure: !cfg.InsecureCookie, SameSite: http.SameSiteStrictMode,
	})
	http.Redirect(w, r, homePath, http.StatusSeeOther)
}

func (a *api) logout(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	insecure := a.opts.Agent != nil && a.opts.Agent.InsecureCookie
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure is only off for local http (AGENT_INSECURE_COOKIE)
		Name: agentauth.CookieName, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: !insecure, SameSite: http.SameSiteStrictMode,
	})
	http.Redirect(w, r, loginPath, http.StatusSeeOther)
}
