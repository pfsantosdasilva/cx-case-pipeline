// Package web serves the agent dashboard: static files embedded in the binary.
package web

import (
	"bytes"
	"embed"
	"net/http"
)

//go:embed static
var static embed.FS

// csp forbids inline script and style, and any third-party origin.
const csp = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self'; " +
	"connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"

type asset struct {
	file        string
	contentType string
}

// routes lists every served path; anything else is a 404 (no directory listing).
var routes = map[string]asset{
	"/agent/":          {"static/index.html", "text/html; charset=utf-8"},
	"/agent/case":      {"static/index.html", "text/html; charset=utf-8"}, // same page, JS reads ?id=
	"/agent/app.js":    {"static/app.js", "text/javascript; charset=utf-8"},
	"/agent/style.css": {"static/style.css", "text/css; charset=utf-8"},
}

// Handler serves the dashboard under /agent/.
func Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		body, err := static.ReadFile(a.file)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Type", a.contentType)
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(body)
		}
	})
}

// LoginPage writes the login form with the given status. When failed is true
// it shows one generic error (no detail about which field was wrong).
func LoginPage(w http.ResponseWriter, status int, failed bool) {
	body, err := static.ReadFile("static/login.html")
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	msg := ""
	if failed {
		msg = `<p class="error" role="alert">Invalid username or password.</p>`
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", csp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(bytes.Replace(body, []byte("<!--ERROR-->"), []byte(msg), 1))
}
