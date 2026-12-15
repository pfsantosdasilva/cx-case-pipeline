package lambdahttp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"

	"github.com/pfsantosdasilva/cx-case-pipeline/internal/httpapi"
)

type ctxKey struct{}

func event(method, path, query string) events.APIGatewayV2HTTPRequest {
	ev := events.APIGatewayV2HTTPRequest{RawPath: path, RawQueryString: query, Headers: map[string]string{"host": "api.example.test"}}
	ev.RequestContext.HTTP.Method = method
	ev.RequestContext.HTTP.SourceIP = "203.0.113.9"
	return ev
}

func TestHandler(t *testing.T) {
	echo := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/echo":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"method": r.Method, "q": r.URL.Query().Get("a"), "body": string(b),
				"ua": r.Header.Get("User-Agent"), "cookie": r.Header.Get("Cookie"),
				"host": r.Host, "ip": r.RemoteAddr, "len": r.ContentLength,
			})
		case "/cookies":
			http.SetCookie(w, &http.Cookie{Name: "a", Value: "1", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
			http.SetCookie(w, &http.Cookie{Name: "b", Value: "2", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
			w.Header().Add("X-Multi", "x")
			w.Header().Add("X-Multi", "y")
			w.WriteHeader(http.StatusCreated)
		case "/bin":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte{0xff, 0x00, 0xfe})
		case "/ctx":
			if r.Context().Value(ctxKey{}) == "v" {
				_, _ = w.Write([]byte("ok"))
			}
		case "/empty":
		default:
			http.NotFound(w, r)
		}
	})

	b64 := base64.StdEncoding.EncodeToString([]byte(`{"x":1}`))
	tests := []struct {
		name   string
		ev     events.APIGatewayV2HTTPRequest
		status int
		check  func(t *testing.T, r events.APIGatewayV2HTTPResponse)
	}{
		{"get with query", event("GET", "/echo", "a=hello%20world"), 200, func(t *testing.T, r events.APIGatewayV2HTTPResponse) {
			var m map[string]any
			if err := json.Unmarshal([]byte(r.Body), &m); err != nil {
				t.Fatal(err)
			}
			if m["method"] != "GET" || m["q"] != "hello world" || m["host"] != "api.example.test" || m["ip"] != "203.0.113.9" {
				t.Fatalf("unexpected: %v", m)
			}
			if r.IsBase64Encoded {
				t.Fatal("json must not be base64")
			}
		}},
		{"post base64 body", func() events.APIGatewayV2HTTPRequest {
			ev := event("POST", "/echo", "")
			ev.Body, ev.IsBase64Encoded = b64, true
			return ev
		}(), 200, func(t *testing.T, r events.APIGatewayV2HTTPResponse) {
			var m map[string]any
			_ = json.Unmarshal([]byte(r.Body), &m)
			if m["body"] != `{"x":1}` || m["len"] != float64(7) {
				t.Fatalf("unexpected: %v", m)
			}
		}},
		{"post plain body", func() events.APIGatewayV2HTTPRequest {
			ev := event("POST", "/echo", "")
			ev.Body = "plain"
			return ev
		}(), 200, func(t *testing.T, r events.APIGatewayV2HTTPResponse) {
			if !strings.Contains(r.Body, `"body":"plain"`) {
				t.Fatalf("body: %s", r.Body)
			}
		}},
		{"headers and cookies in", func() events.APIGatewayV2HTTPRequest {
			ev := event("GET", "/echo", "")
			ev.Headers["user-agent"] = "tester"
			ev.Cookies = []string{"s=1", "t=2"}
			return ev
		}(), 200, func(t *testing.T, r events.APIGatewayV2HTTPResponse) {
			var m map[string]any
			_ = json.Unmarshal([]byte(r.Body), &m)
			if m["ua"] != "tester" || m["cookie"] != "s=1; t=2" {
				t.Fatalf("unexpected: %v", m)
			}
		}},
		{"set-cookie and multi headers out", event("GET", "/cookies", ""), 201, func(t *testing.T, r events.APIGatewayV2HTTPResponse) {
			if len(r.Cookies) != 2 || !strings.HasPrefix(r.Cookies[0], "a=1;") || !strings.HasPrefix(r.Cookies[1], "b=2;") {
				t.Fatalf("cookies: %v", r.Cookies)
			}
			if _, ok := r.Headers["Set-Cookie"]; ok {
				t.Fatal("Set-Cookie must not be in headers")
			}
			if r.Headers["X-Multi"] != "x,y" {
				t.Fatalf("multi: %q", r.Headers["X-Multi"])
			}
		}},
		{"binary response is base64", event("GET", "/bin", ""), 200, func(t *testing.T, r events.APIGatewayV2HTTPResponse) {
			got, err := base64.StdEncoding.DecodeString(r.Body)
			if !r.IsBase64Encoded || err != nil || string(got) != "\xff\x00\xfe" {
				t.Fatalf("resp: %+v", r)
			}
		}},
		{"not found", event("GET", "/nope", ""), 404, nil},
		{"empty response defaults to 200", event("GET", "/empty", ""), 200, nil},
		{"invalid base64 body", func() events.APIGatewayV2HTTPRequest {
			ev := event("POST", "/echo", "")
			ev.Body, ev.IsBase64Encoded = "!!!", true
			return ev
		}(), 400, nil},
	}
	h := Handler(echo)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := h(t.Context(), tc.ev)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != tc.status {
				t.Fatalf("status %d, want %d", resp.StatusCode, tc.status)
			}
			if tc.check != nil {
				tc.check(t, resp)
			}
		})
	}
}

func TestContextPassedThrough(t *testing.T) {
	h := Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Context().Value(ctxKey{}) != "v" {
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	ctx := t.Context()
	resp, _ := h(contextWith(ctx), event("GET", "/", ""))
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestHealthzEndToEnd(t *testing.T) {
	h := Handler(httpapi.New(httpapi.Options{}))
	resp, err := h(t.Context(), event("GET", "/healthz", ""))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || resp.Headers["Content-Type"] != "application/json" {
		t.Fatalf("resp: %+v", resp)
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(resp.Body), &m); err != nil || len(m) != 1 || m["status"] != "ok" {
		t.Fatalf("body %q err %v", resp.Body, err)
	}
	resp, _ = h(t.Context(), event("POST", "/healthz", ""))
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST status %d", resp.StatusCode)
	}
}

func contextWith(parent interface {
	Deadline() (time.Time, bool)
	Done() <-chan struct{}
	Err() error
	Value(any) any
}) context.Context {
	return context.WithValue(parent, ctxKey{}, "v")
}
