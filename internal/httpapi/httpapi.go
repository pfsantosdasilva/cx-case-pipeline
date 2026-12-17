// Package httpapi builds the HTTP handler of the API.
package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/pfsantosdasilva/cx-case-pipeline/internal/bus"
	"github.com/pfsantosdasilva/cx-case-pipeline/internal/web"
)

// Checker probes one dependency.
type Checker interface {
	Name() string
	Check(ctx context.Context) error
}

// Options configure the handler.
type Options struct {
	Checkers     []Checker
	CheckTimeout time.Duration // per-checker timeout, default 2s
	Logger       *slog.Logger
	// Webhook, when set, serves POST /v1/webhooks/cases.
	Webhook http.Handler
	// Form, when set, serves POST /v1/cases.
	Form http.Handler
	// Cases, when set, serves GET /v1/agent/cases, GET /v1/agent/cases/{id},
	// POST /v1/agent/cases/{id}/resolve and the dashboard under /agent/.
	Cases CaseStore
	// Agent protects the agent pages and API with a login. Without a usable
	// configuration those routes answer 503 (never open).
	Agent *AgentAuth
	// CaseTimeout bounds each case lookup, default 3s.
	CaseTimeout time.Duration
	// Relay announces case.resolved on the bus; nil disables it. When the
	// publish fails the case ID goes to Requeue so the worker flushes the outbox.
	Relay   *bus.Relay
	Requeue Enqueuer
}

// Enqueuer puts a case ID on the processing queue.
type Enqueuer interface {
	Enqueue(ctx context.Context, caseID string) error
}

type api struct {
	opts Options
}

// New returns the API handler.
func New(opts Options) http.Handler {
	if opts.CheckTimeout <= 0 {
		opts.CheckTimeout = 2 * time.Second
	}
	if opts.CaseTimeout <= 0 {
		opts.CaseTimeout = 3 * time.Second
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	a := &api{opts: opts}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", a.healthz)
	mux.HandleFunc("GET /readyz", a.readyz)
	if opts.Webhook != nil {
		mux.Handle("POST /v1/webhooks/cases", opts.Webhook)
	}
	if opts.Form != nil {
		mux.Handle("POST /v1/cases", opts.Form)
		pub := web.PublicHandler()
		mux.Handle("GET /{$}", pub) // exact match, not a catch-all; GET also routes HEAD
		mux.Handle("GET /public.js", pub)
		mux.Handle("GET /style.css", pub)
	}
	if opts.Cases != nil {
		// Cloudflare Access sits in front in production; the session login
		// below must hold on its own.
		api := func(h http.HandlerFunc) http.Handler { return a.require(false, h) }
		mux.Handle("GET /v1/agent/cases", api(a.listCases))
		mux.Handle("GET /v1/agent/cases/{id}", api(a.agentCase))
		mux.Handle("POST /v1/agent/cases/{id}/resolve", api(a.resolveCase))
		mux.HandleFunc("GET "+loginPath, a.loginPage)
		mux.HandleFunc("POST "+loginPath, a.login)
		mux.HandleFunc("POST /agent/logout", a.logout)
		mux.Handle("GET /agent/style.css", web.Handler()) // public: the login page needs it
		mux.Handle("/agent/", a.require(true, web.Handler()))
	}
	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (a *api) healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *api) readyz(w http.ResponseWriter, r *http.Request) {
	results := a.runChecks(r.Context())

	ready := true
	for _, status := range results {
		if status != "ok" {
			ready = false
		}
	}
	if ready {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
		return
	}
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
}

// runCheck runs c and returns early when ctx expires, even if the checker
// ignores its context.
func runCheck(ctx context.Context, c Checker) error {
	done := make(chan error, 1)
	go func() { done <- c.Check(ctx) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// runChecks runs all checkers concurrently and returns name -> "ok"|"unavailable".
func (a *api) runChecks(parent context.Context) map[string]string {
	results := make(map[string]string, len(a.opts.Checkers))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, c := range a.opts.Checkers {
		wg.Add(1)
		go func(ctx context.Context) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(ctx, a.opts.CheckTimeout)
			defer cancel()
			status := "ok"
			if err := runCheck(ctx, c); err != nil {
				status = "unavailable"
				a.opts.Logger.Warn("readiness check failed", "check", c.Name(), "error", err.Error())
			}
			mu.Lock()
			results[c.Name()] = status
			mu.Unlock()
		}(parent)
	}
	wg.Wait()
	return results
}
