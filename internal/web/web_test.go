package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandler(t *testing.T) {
	tests := []struct {
		name, method, path string
		code               int
		contentType        string
	}{
		{"index", http.MethodGet, "/agent/", 200, "text/html; charset=utf-8"},
		{"detail page", http.MethodGet, "/agent/case?id=x", 200, "text/html; charset=utf-8"},
		{"script", http.MethodGet, "/agent/app.js", 200, "text/javascript; charset=utf-8"},
		{"style", http.MethodGet, "/agent/style.css", 200, "text/css; charset=utf-8"},
		{"head", http.MethodHead, "/agent/", 200, "text/html; charset=utf-8"},
		{"unknown asset", http.MethodGet, "/agent/secret.txt", 404, ""},
		{"directory not listed", http.MethodGet, "/agent/static/", 404, ""},
		{"embed path not served", http.MethodGet, "/agent/static/index.html", 404, ""},
		{"traversal", http.MethodGet, "/agent/../etc/passwd", 404, ""},
		{"post", http.MethodPost, "/agent/", 405, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), tt.method, tt.path, nil))
			if rec.Code != tt.code {
				t.Fatalf("code = %d, want %d", rec.Code, tt.code)
			}
			if tt.code != 200 {
				return
			}
			h := rec.Header()
			if h.Get("Content-Type") != tt.contentType {
				t.Fatalf("content type = %q", h.Get("Content-Type"))
			}
			if csp := h.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") ||
				!strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "object-src 'none'") || strings.Contains(csp, "unsafe-inline") {
				t.Fatalf("csp = %q", csp)
			}
			if h.Get("Cache-Control") != "no-cache" {
				t.Fatalf("cache-control = %q", h.Get("Cache-Control"))
			}
			if tt.method == http.MethodGet && rec.Body.Len() == 0 {
				t.Fatal("empty body")
			}
			if tt.method == http.MethodHead && rec.Body.Len() != 0 {
				t.Fatal("HEAD with body")
			}
		})
	}
}

func TestIndexHasNoInlineCode(t *testing.T) {
	rec := httptest.NewRecorder()
	Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/agent/", nil))
	body := rec.Body.String()
	for _, bad := range []string{"<style", "onclick=", "style=", "javascript:"} {
		if strings.Contains(body, bad) {
			t.Fatalf("index.html contains %q", bad)
		}
	}
	if strings.Contains(body, "<script>") {
		t.Fatal("inline script")
	}
}

func TestAppScriptSafeAndHasQueue(t *testing.T) {
	rec := httptest.NewRecorder()
	Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/agent/app.js", nil))
	js := rec.Body.String()
	for _, bad := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "eval(", "document.write"} {
		if strings.Contains(js, bad) {
			t.Fatalf("app.js uses %s", bad)
		}
	}
	for _, want := range []string{"Human queue", "/resolve"} {
		if !strings.Contains(js, want) {
			t.Fatalf("app.js missing %q", want)
		}
	}
}

func TestPublicHandler(t *testing.T) {
	tests := []struct {
		name, method, path string
		code               int
		contentType        string
	}{
		{"page", http.MethodGet, "/", 200, "text/html; charset=utf-8"},
		{"head", http.MethodHead, "/", 200, "text/html; charset=utf-8"},
		{"script", http.MethodGet, "/public.js", 200, "text/javascript; charset=utf-8"},
		{"style", http.MethodGet, "/style.css", 200, "text/css; charset=utf-8"},
		{"post", http.MethodPost, "/", 405, ""},
		{"unknown", http.MethodGet, "/other", 404, ""},
		{"dashboard not here", http.MethodGet, "/agent/", 404, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			PublicHandler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), tt.method, tt.path, nil))
			if rec.Code != tt.code {
				t.Fatalf("code = %d, want %d", rec.Code, tt.code)
			}
			if tt.code != 200 {
				return
			}
			h := rec.Header()
			csp := h.Get("Content-Security-Policy")
			if h.Get("Content-Type") != tt.contentType || !strings.Contains(csp, "script-src 'self'") ||
				strings.Contains(csp, "unsafe-inline") || h.Get("Cache-Control") != "no-cache" {
				t.Fatalf("headers = %v", h)
			}
			if tt.method == http.MethodHead && rec.Body.Len() != 0 {
				t.Fatal("HEAD with body")
			}
		})
	}
}

func TestPublicPageNoInlineCode(t *testing.T) {
	rec := httptest.NewRecorder()
	PublicHandler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	body := rec.Body.String()
	for _, bad := range []string{"onclick=", "onsubmit=", "style=", "<script>", "innerHTML"} {
		if strings.Contains(body, bad) {
			t.Fatalf("page contains %q", bad)
		}
	}
	for _, want := range []string{"do not submit real or personal data", "24 hours", "github.com/pfsantosdasilva/cx-case-pipeline"} {
		if !strings.Contains(body, want) {
			t.Fatalf("page missing %q", want)
		}
	}
}
