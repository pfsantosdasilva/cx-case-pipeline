package httpapi

import "net/http"

// securityDefaults are set on every response before the handler runs, so a
// handler that sets its own value for one of them (the HTML pages set their
// own Content-Security-Policy and Cache-Control) overrides the default.
var securityDefaults = [][2]string{
	{"X-Content-Type-Options", "nosniff"},
	{"Referrer-Policy", "no-referrer"},
	{"X-Frame-Options", "DENY"},
	{"Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()"},
	{"Cross-Origin-Opener-Policy", "same-origin"},
	{"Cross-Origin-Resource-Policy", "same-origin"},
	{"Strict-Transport-Security", "max-age=31536000; includeSubDomains"},
	// Right for JSON; pages override it.
	{"Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'"},
	{"Cache-Control", "no-store"},
}

// SecurityHeaders adds the security headers to every response. Wrap it
// outside every other middleware so error responses carry them too.
func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		for _, kv := range securityDefaults {
			h.Set(kv[0], kv[1])
		}
		next.ServeHTTP(w, r)
	})
}
