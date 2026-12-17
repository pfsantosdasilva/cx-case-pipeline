package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeChecker struct {
	name string
	fn   func(ctx context.Context) error
}

func (f fakeChecker) Name() string                    { return f.name }
func (f fakeChecker) Check(ctx context.Context) error { return f.fn(ctx) }

func ok(context.Context) error { return nil }

func newHandler(cs ...Checker) http.Handler {
	return New(Options{
		Checkers:     cs,
		CheckTimeout: 100 * time.Millisecond,
		Logger:       slog.New(slog.NewJSONHandler(io.Discard, nil)),
	})
}

func TestHealthz(t *testing.T) {
	rec := httptest.NewRecorder()
	newHandler(fakeChecker{"dynamodb", func(context.Context) error { t.Fatal("healthz must not call deps"); return nil }}).
		ServeHTTP(rec, newReq(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body) != 1 || body["status"] != "ok" {
		t.Fatalf("body = %v", body)
	}
}

func TestReadyz(t *testing.T) {
	tests := []struct {
		name     string
		checkers []Checker
		wantCode int
		maxDur   time.Duration
	}{
		{
			name:     "all ok",
			checkers: []Checker{fakeChecker{"a", ok}, fakeChecker{"b", ok}},
			wantCode: http.StatusOK,
		},
		{
			name:     "no checkers",
			wantCode: http.StatusOK,
		},
		{
			name: "one failing, error text not leaked",
			checkers: []Checker{fakeChecker{"a", ok},
				fakeChecker{"b", func(context.Context) error { return errors.New("secret internal detail") }}},
			wantCode: http.StatusServiceUnavailable,
		},
		{
			name: "one timing out",
			checkers: []Checker{fakeChecker{"a", ok},
				fakeChecker{"slow", func(context.Context) error { time.Sleep(2 * time.Second); return nil }}},
			wantCode: http.StatusServiceUnavailable,
			maxDur:   time.Second,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			start := time.Now()
			newHandler(tt.checkers...).ServeHTTP(rec, newReq(http.MethodGet, "/readyz", nil))
			if tt.maxDur > 0 && time.Since(start) > tt.maxDur {
				t.Fatalf("took %v, want < %v", time.Since(start), tt.maxDur)
			}
			if rec.Code != tt.wantCode {
				t.Fatalf("code = %d, want %d", rec.Code, tt.wantCode)
			}
			if strings.Contains(rec.Body.String(), "secret internal detail") {
				t.Fatal("raw error leaked to client")
			}
			var body map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			wantStatus := "ready"
			if tt.wantCode != http.StatusOK {
				wantStatus = "unavailable"
			}
			if len(body) != 1 || body["status"] != wantStatus {
				t.Fatalf("body = %v, want only status %q", body, wantStatus)
			}
		})
	}
}

func TestMethodNotAllowed(t *testing.T) {
	rec := httptest.NewRecorder()
	newHandler().ServeHTTP(rec, newReq(http.MethodPost, "/healthz", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("code = %d", rec.Code)
	}
}

func newReq(method, target string, _ io.Reader) *http.Request {
	return httptest.NewRequestWithContext(context.Background(), method, target, nil)
}

func TestWebhookRoute(t *testing.T) {
	h := New(Options{Webhook: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) })})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, newReq(http.MethodPost, "/v1/webhooks/cases", nil))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST code = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, newReq(http.MethodGet, "/v1/webhooks/cases", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET code = %d", rec.Code)
	}
}

func TestFormRoute(t *testing.T) {
	h := New(Options{Form: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) })})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/cases", nil))
	if rec.Code != http.StatusCreated {
		t.Fatalf("code = %d", rec.Code)
	}
}

func TestPublicPageRoutes(t *testing.T) {
	form := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) })
	tests := []struct {
		name   string
		opts   Options
		method string
		path   string
		code   int
	}{
		{"page", Options{Form: form}, http.MethodGet, "/", 200},
		{"head", Options{Form: form}, http.MethodHead, "/", 200},
		{"script", Options{Form: form}, http.MethodGet, "/public.js", 200},
		{"style", Options{Form: form}, http.MethodGet, "/style.css", 200},
		{"post root", Options{Form: form}, http.MethodPost, "/", 405},
		{"unknown stays 404", Options{Form: form}, http.MethodGet, "/nope", 404},
		{"no form, no page", Options{}, http.MethodGet, "/", 404},
		{"no form, no script", Options{}, http.MethodGet, "/public.js", 404},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			SecurityHeaders(New(tt.opts)).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), tt.method, tt.path, nil))
			if rec.Code != tt.code {
				t.Fatalf("code = %d, want %d", rec.Code, tt.code)
			}
			if tt.code == 200 && !strings.Contains(rec.Header().Get("Content-Security-Policy"), "script-src 'self'") {
				t.Fatalf("csp = %q", rec.Header().Get("Content-Security-Policy"))
			}
		})
	}
}
