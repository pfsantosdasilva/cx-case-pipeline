package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/store/memory"
)

func seedMany(t *testing.T, repo *memory.Repo, n int) []cases.Case {
	t.Helper()
	var out []cases.Case
	for i := 0; i < n; i++ {
		at := time.Date(2026, 1, 2, 3, 4, i, 0, time.UTC)
		c, err := cases.New(cases.NewInput{
			ID: cases.DeterministicID(cases.SourceForm, string(rune('a'+i%26))+strings.Repeat("x", i/26)), Source: cases.SourceForm,
			Subject: "S" + string(rune('A'+i%26)), Body: "secret body text",
		}, func() time.Time { return at }, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := repo.Create(context.Background(), c); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

func getList(h http.Handler, target string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

type listBody struct {
	Cases []map[string]any `json:"cases"`
}

func TestListCases(t *testing.T) {
	repo := memory.New()
	seeded := seedMany(t, repo, 3)
	if _, err := repo.UpdateStatus(context.Background(), seeded[0].ID, 1, cases.StatusHumanQueue, time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	h := agentHandler(repo)

	tests := []struct {
		name, query string
		code        int
		ids         []string
	}{
		{"all newest first", "", 200, []string{seeded[0].ID, seeded[2].ID, seeded[1].ID}},
		{"by status", "?status=human_queue", 200, []string{seeded[0].ID}},
		{"empty status filter result", "?status=resolved", 200, nil},
		{"invalid status", "?status=bogus", 400, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := getList(h, "/v1/agent/cases"+tt.query, nil)
			if rec.Code != tt.code {
				t.Fatalf("code = %d (%s)", rec.Code, rec.Body)
			}
			if tt.code != 200 {
				if !strings.Contains(rec.Body.String(), "invalid_status") {
					t.Fatalf("body = %s", rec.Body)
				}
				return
			}
			if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("headers = %v", rec.Header())
			}
			if strings.Contains(rec.Body.String(), "secret body text") || strings.Contains(rec.Body.String(), `"body"`) {
				t.Fatal("list leaks body")
			}
			var got listBody
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if len(got.Cases) != len(tt.ids) {
				t.Fatalf("got %d cases, want %d", len(got.Cases), len(tt.ids))
			}
			for i, id := range tt.ids {
				if got.Cases[i]["id"] != id {
					t.Fatalf("case %d = %v, want %s", i, got.Cases[i]["id"], id)
				}
			}
			if len(tt.ids) > 0 {
				for _, k := range []string{"status", "category", "source", "subject", "created_at", "updated_at"} {
					if _, ok := got.Cases[0][k]; !ok {
						t.Fatalf("missing %s", k)
					}
				}
			}
		})
	}
}

func TestListCasesEmptyIsArray(t *testing.T) {
	rec := getList(agentHandler(memory.New()), "/v1/agent/cases", nil)
	if strings.TrimSpace(rec.Body.String()) != `{"cases":[]}` {
		t.Fatalf("body = %s", rec.Body)
	}
}

func TestListCasesETag(t *testing.T) {
	repo := memory.New()
	seedMany(t, repo, 2)
	h := agentHandler(repo)
	first := getList(h, "/v1/agent/cases", nil)
	etag := first.Header().Get("ETag")
	if !strings.HasPrefix(etag, `"`) || strings.HasPrefix(etag, "W/") {
		t.Fatalf("etag = %q", etag)
	}
	for _, inm := range []string{etag, `"other", ` + etag, "*"} {
		rec := getList(h, "/v1/agent/cases", map[string]string{"If-None-Match": inm})
		if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("If-None-Match %q: code %d body %q", inm, rec.Code, rec.Body)
		}
	}
	if rec := getList(h, "/v1/agent/cases", map[string]string{"If-None-Match": `"stale"`}); rec.Code != 200 {
		t.Fatalf("stale etag code = %d", rec.Code)
	}
	// a change produces a new ETag
	if err := repo.Create(context.Background(), mustCase(t, "third")); err != nil {
		t.Fatal(err)
	}
	if rec := getList(h, "/v1/agent/cases", map[string]string{"If-None-Match": etag}); rec.Code != 200 || rec.Header().Get("ETag") == etag {
		t.Fatalf("after change: code %d etag %q", rec.Code, rec.Header().Get("ETag"))
	}
}

func mustCase(t *testing.T, ref string) cases.Case {
	t.Helper()
	c, err := cases.New(cases.NewInput{
		ID: cases.DeterministicID(cases.SourceWebhook, ref), Source: cases.SourceWebhook, Subject: "X", Body: "b",
	}, func() time.Time { return time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC) }, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type limitSpy struct {
	failingReader
	gotLimit int
}

func (l *limitSpy) List(_ context.Context, _ *cases.Status, limit int) ([]cases.Case, error) {
	l.gotLimit = limit
	return nil, nil
}

func TestListCasesLimit(t *testing.T) {
	spy := &limitSpy{}
	if rec := getList(agentHandler(spy), "/v1/agent/cases", nil); rec.Code != 200 {
		t.Fatalf("code = %d", rec.Code)
	}
	if spy.gotLimit != 200 {
		t.Fatalf("limit = %d, want 200", spy.gotLimit)
	}
}

func TestListCasesStoreError(t *testing.T) {
	rec := getList(agentHandler(failingReader{err: errors.New("boom secret")}), "/v1/agent/cases", nil)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "boom secret") {
		t.Fatalf("code = %d body = %s", rec.Code, rec.Body)
	}
}

func TestListCasesTimeout(t *testing.T) {
	h := newAuthed(Options{Cases: slowReader{}, CaseTimeout: 20 * time.Millisecond})
	if rec := getList(h, "/v1/agent/cases", nil); rec.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d", rec.Code)
	}
}

func TestDashboardRoutedOnlyWithCases(t *testing.T) {
	if rec := getList(agentHandler(memory.New()), "/agent/", nil); rec.Code != 200 || rec.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("code = %d", rec.Code)
	}
	if rec := getList(New(Options{}), "/agent/", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("without Cases: code = %d", rec.Code)
	}
}
