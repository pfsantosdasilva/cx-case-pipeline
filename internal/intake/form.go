package intake

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pfsantosdasilva/cx-case-pipeline/internal/cases"
	"github.com/pfsantosdasilva/cx-case-pipeline/internal/ratelimit"
)

// MaxFormBodyBytes caps the web form request body.
const MaxFormBodyBytes = 16 << 10

// DailyCapKey is the limiter key of the global form cap.
const DailyCapKey = "form:daily"

// HeaderIdempotencyKey is the optional idempotency header of the form.
const HeaderIdempotencyKey = "Idempotency-Key"

var idemKeyRe = regexp.MustCompile(`^[A-Za-z0-9_-]{8,128}$`)

// FormHandler serves POST /v1/cases (the public web form).
type FormHandler struct {
	Repo    cases.Repository
	Queue   Enqueuer
	Limiter ratelimit.Limiter
	// DailyCap, when set, caps all form submissions across visitors per UTC
	// day (use a 24 h window). It is checked after the per-visitor limit and
	// after validation, so invalid bodies never burn it; an idempotent replay
	// of an existing case still counts (it is only known after the store call).
	DailyCap ratelimit.Limiter
	// ClientSalt keys ClientKey; the raw IP is never stored or logged.
	ClientSalt []byte
	Now        cases.Clock   // default time.Now
	Timeout    time.Duration // per outbound call, default 3s
	Logger     *slog.Logger  // default slog.Default
}

type formPayload struct {
	CustomerEmail string `json:"customer_email"`
	Subject       string `json:"subject"`
	Body          string `json:"body"`
}

// ClientIP returns the visitor's address. In production Cloudflare is the only
// way in and sets CF-Connecting-IP, so it is trusted when it parses as an IP.
// Locally there is no Cloudflare, so it falls back to the RemoteAddr host.
func ClientIP(r *http.Request) string {
	if v := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); v != "" {
		if a, err := netip.ParseAddr(v); err == nil {
			return a.String()
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// ClientKeyInfo is the HKDF-like label used to derive the client-key salt.
const ClientKeyInfo = "client-key/v1"

// DeriveClientSalt derives the client-key salt from an existing secret, so no
// extra secret has to be stored.
func DeriveClientSalt(secret []byte) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(ClientKeyInfo))
	return m.Sum(nil)
}

// ClientKey returns a pseudonymous key for the visitor: a short HMAC of the
// address (the /64 prefix for IPv6, so rotating inside a /64 gains nothing).
// Used for rate limits and logs instead of the raw IP.
func ClientKey(r *http.Request, salt []byte) string {
	norm := ClientIP(r)
	if a, err := netip.ParseAddr(norm); err == nil {
		a = a.Unmap()
		if a.Is6() {
			if p, err := a.Prefix(64); err == nil {
				norm = p.String()
			}
		} else {
			norm = a.String()
		}
	}
	m := hmac.New(sha256.New, salt)
	m.Write([]byte(norm))
	return hex.EncodeToString(m.Sum(nil)[:16])
}

// ServeHTTP implements http.Handler.
func (h *FormHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	now, timeout, log := h.Now, h.Timeout, h.Logger
	if now == nil {
		now = time.Now
	}
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	if log == nil {
		log = slog.Default()
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	client := ClientKey(r, h.ClientSalt)
	allowed, retry, err := h.Limiter.Allow(ctx, client)
	if err != nil {
		log.Error("rate limiter failed", "error", err.Error())
		fail(w, http.StatusServiceUnavailable, "unavailable", "Temporarily unavailable, retry")
		return
	}
	if !allowed {
		secs := int(retry.Seconds()) + 1
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		fail(w, http.StatusTooManyRequests, "rate_limited", "Too many submissions, try again later")
		return
	}

	key := r.Header.Get(HeaderIdempotencyKey)
	if key != "" && !idemKeyRe.MatchString(key) {
		fail(w, http.StatusBadRequest, "validation_failed", "Invalid Idempotency-Key", "must be 8-128 characters of A-Z a-z 0-9 _ -")
		return
	}

	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxFormBodyBytes))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			fail(w, http.StatusRequestEntityTooLarge, "payload_too_large", "Request body is too large")
			return
		}
		fail(w, http.StatusBadRequest, "invalid_request", "Could not read request body")
		return
	}
	var p formPayload
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil || dec.More() {
		fail(w, http.StatusBadRequest, "invalid_json", "Body must be one JSON object with known fields only")
		return
	}
	if strings.TrimSpace(p.CustomerEmail) == "" {
		fail(w, http.StatusBadRequest, "validation_failed", "Invalid case", "customer_email is required")
		return
	}
	in := cases.NewInput{
		Source: cases.SourceForm, Subject: p.Subject, Body: p.Body, CustomerEmail: p.CustomerEmail,
	}
	if key != "" {
		// Scoped to the visitor so one visitor cannot collide with another's key.
		in.ID = cases.DeterministicID(cases.SourceForm, client+"|"+key)
	}
	c, err := cases.New(in, now, rand.Reader)
	if err != nil {
		fail(w, http.StatusBadRequest, "validation_failed", "Invalid case", strings.Split(err.Error(), "\n")...)
		return
	}

	if h.DailyCap != nil {
		capOK, capRetry, err := h.DailyCap.Allow(ctx, DailyCapKey)
		if err != nil {
			log.Error("daily cap check failed", "error", err.Error())
			fail(w, http.StatusServiceUnavailable, "unavailable", "Temporarily unavailable, retry")
			return
		}
		if !capOK {
			log.Warn("form daily cap reached", "client", client)
			w.Header().Set("Retry-After", strconv.Itoa(int(capRetry.Seconds())+1))
			fail(w, http.StatusTooManyRequests, "daily_limit", "Daily submission limit reached, try again tomorrow")
			return
		}
	}

	res, ok := store(ctx, w, h.Repo, h.Queue, log, c)
	if !ok {
		return
	}
	status := http.StatusCreated
	if res.Duplicate {
		status = http.StatusOK
	}
	writeJSON(w, status, map[string]any{"id": c.ID, "status": res.Status})
}
