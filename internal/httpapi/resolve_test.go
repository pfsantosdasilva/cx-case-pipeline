package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/store/memory"
)

type resolveView struct {
	Case struct {
		Status string `json:"status"`
	} `json:"case"`
	History []struct {
		Kind  string            `json:"kind"`
		Actor string            `json:"actor"`
		Data  map[string]string `json:"data"`
	} `json:"history"`
}

func (v resolveView) count(kind string) (n int) {
	for _, h := range v.History {
		if h.Kind == kind {
			n++
		}
	}
	return n
}

func (v resolveView) last(kind string) (e struct {
	Kind  string            `json:"kind"`
	Actor string            `json:"actor"`
	Data  map[string]string `json:"data"`
}) {
	for _, h := range v.History {
		if h.Kind == kind {
			e = h
		}
	}
	return e
}

// seedAt creates a case and walks it through the given statuses.
func seedAt(t *testing.T, repo *memory.Repo, path ...cases.Status) cases.Case {
	t.Helper()
	c := seedCase(t, repo)
	ctx := context.Background()
	at := c.UpdatedAt
	for _, to := range path {
		at = at.Add(time.Second)
		var err error
		if c, err = repo.UpdateStatus(ctx, c.ID, c.Version, to, at); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func postResolve(h http.Handler, id, body string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/agent/cases/"+id+"/resolve", strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func errKey(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var e map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("body = %s", rec.Body)
	}
	return e["error"]
}

func TestResolveSuccess(t *testing.T) {
	paths := map[string][]cases.Status{
		"auto_replied": {cases.StatusClassified, cases.StatusAutoReplied},
		"routed":       {cases.StatusClassified, cases.StatusRouted},
		"human_queue":  {cases.StatusHumanQueue},
	}
	for name, path := range paths {
		t.Run(name, func(t *testing.T) {
			repo := memory.New()
			c := seedAt(t, repo, path...)
			rec := postResolve(agentHandler(repo), c.ID, `{"resolution":"  refund issued "}`, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("code = %d body = %s", rec.Code, rec.Body)
			}
			var v resolveView
			if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
				t.Fatal(err)
			}
			if v.Case.Status != "resolved" || v.count("resolved") != 1 {
				t.Fatalf("view = %+v", v)
			}
			last := v.last("resolved")
			if last.Kind != "resolved" || last.Data["resolution"] != "refund issued" ||
				last.Data["resolved_by"] != "agent" || last.Data["from"] != name {
				t.Fatalf("last = %+v", last)
			}
		})
	}
}

func TestResolveIdempotent(t *testing.T) {
	repo := memory.New()
	c := seedAt(t, repo, cases.StatusHumanQueue)
	h := agentHandler(repo)
	for i := 0; i < 3; i++ {
		rec := postResolve(h, c.ID, `{"resolution":"done"}`, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("call %d code = %d", i, rec.Code)
		}
		var v resolveView
		_ = json.Unmarshal(rec.Body.Bytes(), &v)
		if v.Case.Status != "resolved" || v.count("resolved") != 1 {
			t.Fatalf("call %d view = %+v", i, v)
		}
	}
	// a different text on an already resolved case changes nothing
	rec := postResolve(h, c.ID, `{"resolution":"other"}`, nil)
	var v resolveView
	_ = json.Unmarshal(rec.Body.Bytes(), &v)
	if rec.Code != http.StatusOK || v.count("resolved") != 1 || v.last("resolved").Data["resolution"] != "done" {
		t.Fatalf("code = %d view = %+v", rec.Code, v)
	}
}

func TestResolveConcurrent(t *testing.T) {
	repo := memory.New()
	c := seedAt(t, repo, cases.StatusClassified, cases.StatusRouted)
	h := agentHandler(repo)
	const n = 20
	codes := make([]int, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = postResolve(h, c.ID, `{"resolution":"done"}`, nil).Code
		}()
	}
	wg.Wait()
	for i, code := range codes {
		if code != http.StatusOK {
			t.Fatalf("call %d code = %d", i, code)
		}
	}
	hist, _ := repo.ListHistory(context.Background(), c.ID)
	resolved := 0
	for _, e := range hist {
		if e.Kind == cases.KindResolved {
			resolved++
		}
	}
	if resolved != 1 {
		t.Fatalf("resolved entries = %d", resolved)
	}
}

func TestResolveRejected(t *testing.T) {
	repo := memory.New()
	received := seedAt(t, repo)
	classifiedRepo := memory.New()
	classified := seedAt(t, classifiedRepo, cases.StatusClassified)
	missing := cases.DeterministicID(cases.SourceForm, "nope")

	tests := []struct {
		name   string
		repo   *memory.Repo
		id     string
		body   string
		code   int
		errKey string
	}{
		{"received", repo, received.ID, `{"resolution":"x"}`, 409, "not_resolvable"},
		{"classified", classifiedRepo, classified.ID, `{"resolution":"x"}`, 409, "not_resolvable"},
		{"unknown id", repo, missing, `{"resolution":"x"}`, 404, "not_found"},
		{"bad id", repo, "nope", `{"resolution":"x"}`, 400, "invalid_id"},
		{"bad json", repo, received.ID, `{`, 400, "invalid_json"},
		{"empty body", repo, received.ID, ``, 400, "invalid_json"},
		{"trailing data", repo, received.ID, `{"resolution":"x"} {}`, 400, "invalid_json"},
		{"unknown field", repo, received.ID, `{"resolution":"x","status":"routed"}`, 400, "invalid_json"},
		{"wrong type", repo, received.ID, `{"resolution":5}`, 400, "invalid_json"},
		{"missing resolution", repo, received.ID, `{}`, 400, "invalid_resolution"},
		{"empty resolution", repo, received.ID, `{"resolution":""}`, 400, "invalid_resolution"},
		{"blank resolution", repo, received.ID, `{"resolution":"   "}`, 400, "invalid_resolution"},
		{"too long", repo, received.ID, `{"resolution":"` + strings.Repeat("a", 2001) + `"}`, 400, "invalid_resolution"},
		{"too long runes", repo, received.ID, `{"resolution":"` + strings.Repeat("é", 2001) + `"}`, 400, "invalid_resolution"},
		{"oversized body", repo, received.ID, `{"resolution":"` + strings.Repeat("a", 9000) + `"}`, 413, "body_too_large"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := postResolve(agentHandler(tt.repo), tt.id, tt.body, nil)
			if rec.Code != tt.code || errKey(t, rec) != tt.errKey {
				t.Fatalf("code = %d body = %s", rec.Code, rec.Body)
			}
		})
	}
	for _, r := range []*memory.Repo{repo, classifiedRepo} {
		for _, id := range []string{received.ID, classified.ID} {
			if hist, _ := r.ListHistory(context.Background(), id); len(hist) != 3 {
				t.Fatalf("history changed: %d entries", len(hist))
			}
		}
	}
}

func TestResolveLimitsAccepted(t *testing.T) {
	repo := memory.New()
	c := seedAt(t, repo, cases.StatusHumanQueue)
	// 2000 multibyte characters plus a long header must still fit the history entry
	rec := postResolve(agentHandler(repo), c.ID, `{"resolution":"`+strings.Repeat("é", 2000)+`"}`,
		map[string]string{accessEmailHeader: strings.Repeat("a", 300) + "@example.com"})
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d body = %s", rec.Code, rec.Body)
	}
	var v resolveView
	_ = json.Unmarshal(rec.Body.Bytes(), &v)
	if got := len(v.last("resolved").Data["resolved_by"]); got != maxResolvedByLength {
		t.Fatalf("resolved_by length = %d", got)
	}
}

func TestResolvedBy(t *testing.T) {
	tests := []struct {
		name, header, want string
	}{
		{"default", "", "agent"},
		{"blank", "   ", "agent"},
		{"email", "ana@example.com", "ana@example.com"},
		{"trimmed", " ana@example.com ", "ana@example.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := memory.New()
			c := seedAt(t, repo, cases.StatusHumanQueue)
			hdr := map[string]string{}
			if tt.header != "" {
				hdr[accessEmailHeader] = tt.header
			}
			rec := postResolve(agentHandler(repo), c.ID, `{"resolution":"ok"}`, hdr)
			var v resolveView
			_ = json.Unmarshal(rec.Body.Bytes(), &v)
			last := v.last("resolved")
			if last.Data["resolved_by"] != tt.want || last.Actor != "agent:"+tt.want {
				t.Fatalf("last = %+v", last)
			}
		})
	}
}

func TestResolveStoreErrors(t *testing.T) {
	repo := memory.New()
	c := seedAt(t, repo, cases.StatusHumanQueue)
	tests := []struct {
		name  string
		store CaseStore
	}{
		{"get fails", failingReader{errors.New("boom secret")}},
		{"append fails", appendFails{repo}},
		{"update fails", updateFails{repo}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := postResolve(agentHandler(tt.store), c.ID, `{"resolution":"ok"}`, nil)
			if rec.Code != http.StatusInternalServerError || errKey(t, rec) != "internal" || strings.Contains(rec.Body.String(), "boom") {
				t.Fatalf("code = %d body = %s", rec.Code, rec.Body)
			}
		})
	}
}

type appendFails struct{ *memory.Repo }

func (appendFails) AppendHistory(context.Context, cases.HistoryEntry) error {
	return errors.New("boom")
}

type updateFails struct{ *memory.Repo }

func (updateFails) UpdateStatus(context.Context, string, int, cases.Status, time.Time) (cases.Case, error) {
	return cases.Case{}, errors.New("boom")
}
