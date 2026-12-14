package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSecurityHeaders(t *testing.T) {
	originAuth := strings.Repeat("x", 32) // test value, not a credential
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/page" {
			w.Header().Set("Content-Security-Policy", "default-src 'self'; object-src 'none'")
			w.Header().Set("Cache-Control", "no-cache")
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	h := SecurityHeaders(RequireOrigin([]byte(originAuth), inner))

	defaults := map[string]string{
		"X-Content-Type-Options":       "nosniff",
		"Referrer-Policy":              "no-referrer",
		"X-Frame-Options":              "DENY",
		"Permissions-Policy":           "camera=(), microphone=(), geolocation=(), payment=()",
		"Cross-Origin-Opener-Policy":   "same-origin",
		"Cross-Origin-Resource-Policy": "same-origin",
		"Strict-Transport-Security":    "max-age=31536000; includeSubDomains",
		"Content-Security-Policy":      "default-src 'none'; frame-ancestors 'none'; base-uri 'none'",
		"Cache-Control":                "no-store",
	}
	tests := []struct {
		name   string
		path   string
		origin string
		code   int
		want   map[string]string // overrides on top of defaults
	}{
		{"json 200", "/healthz", originAuth, http.StatusOK, nil},
		{"origin 403", "/healthz", "", http.StatusForbidden, nil},
		{"handler override wins", "/page", originAuth, http.StatusOK, map[string]string{
			"Content-Security-Policy": "default-src 'self'; object-src 'none'",
			"Cache-Control":           "no-cache",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tt.path, nil)
			if tt.origin != "" {
				req.Header.Set(HeaderOriginAuth, tt.origin)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tt.code {
				t.Fatalf("code = %d, want %d", rec.Code, tt.code)
			}
			for k, v := range defaults {
				if o, ok := tt.want[k]; ok {
					v = o
				}
				if got := rec.Header().Get(k); got != v {
					t.Errorf("%s = %q, want %q", k, got, v)
				}
			}
		})
	}
}
