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

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/store/memory"
)

type failingReader struct{ err error }

func (f failingReader) Get(context.Context, string) (cases.Case, error) { return cases.Case{}, f.err }
func (f failingReader) ListHistory(context.Context, string) ([]cases.HistoryEntry, error) {
	return nil, f.err
}

func (f failingReader) List(context.Context, *cases.Status, int) ([]cases.Case, error) {
	return nil, f.err
}

func (f failingReader) UpdateStatus(context.Context, string, int, cases.Status, time.Time) (cases.Case, error) {
	return cases.Case{}, f.err
}
func (f failingReader) AppendHistory(context.Context, cases.HistoryEntry) error { return f.err }

func agentHandler(cr CaseStore) http.Handler {
	return newAuthed(Options{Cases: cr, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
}

func seedCase(t *testing.T, repo *memory.Repo) cases.Case {
	t.Helper()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	c, err := cases.New(cases.NewInput{
		ID: cases.DeterministicID(cases.SourceWebhook, "ref-1"), Source: cases.SourceWebhook,
		Subject: "Late", Body: "Where is my parcel?", CustomerEmail: "c@example.com", ExternalRef: "ref-1",
	}, func() time.Time { return at }, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := repo.Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	// appended out of order: the response must be oldest first
	for _, kind := range []string{cases.KindRuleApplied, cases.KindReceived, cases.KindClassified} {
		order := map[string]int{cases.KindReceived: 0, cases.KindClassified: 1, cases.KindRuleApplied: 2}[kind]
		ts := at.Add(time.Duration(order) * time.Second)
		if err := repo.AppendHistory(ctx, cases.HistoryEntry{
			CaseID: c.ID, ID: cases.DeterministicEntryID(ts, c.ID, kind), At: ts, Kind: kind,
			Actor: cases.ActorSystem, Data: map[string]string{"k": kind},
		}); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func TestAgentCase(t *testing.T) {
	repo := memory.New()
	c := seedCase(t, repo)

	tests := []struct {
		name   string
		method string
		path   string
		reader CaseStore
		code   int
		errKey string
	}{
		{"ok", http.MethodGet, "/v1/agent/cases/" + c.ID, repo, http.StatusOK, ""},
		{"bad id", http.MethodGet, "/v1/agent/cases/not-an-id", repo, http.StatusBadRequest, "invalid_id"},
		{"lowercase id", http.MethodGet, "/v1/agent/cases/" + strings.ToLower(c.ID), repo, http.StatusBadRequest, "invalid_id"},
		{"unknown id", http.MethodGet, "/v1/agent/cases/" + cases.DeterministicID(cases.SourceForm, "x"), repo, http.StatusNotFound, "not_found"},
		{"store error", http.MethodGet, "/v1/agent/cases/" + c.ID, failingReader{errors.New("boom secret")}, http.StatusInternalServerError, "internal"},
		{"method not allowed", http.MethodPost, "/v1/agent/cases/" + c.ID, repo, http.StatusMethodNotAllowed, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			agentHandler(tt.reader).ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), tt.method, tt.path, nil))
			if rec.Code != tt.code {
				t.Fatalf("code = %d, want %d (%s)", rec.Code, tt.code, rec.Body)
			}
			if strings.Contains(rec.Body.String(), "boom secret") {
				t.Fatal("store error leaked")
			}
			if tt.errKey != "" {
				var e map[string]string
				if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || e["error"] != tt.errKey {
					t.Fatalf("body = %s", rec.Body)
				}
			}
			if tt.code != http.StatusOK {
				return
			}
			var got struct {
				Case    map[string]any `json:"case"`
				History []struct {
					Kind string            `json:"kind"`
					Data map[string]string `json:"data"`
				} `json:"history"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Case["id"] != c.ID || got.Case["status"] != "received" || got.Case["source"] != "webhook" ||
				got.Case["subject"] != "Late" || got.Case["created_at"] == nil {
				t.Fatalf("case = %v", got.Case)
			}
			for _, banned := range []string{"version", "expires_at", "Version", "ExpiresAt"} {
				if _, ok := got.Case[banned]; ok {
					t.Fatalf("case exposes %s", banned)
				}
			}
			var kinds []string
			for _, h := range got.History {
				kinds = append(kinds, h.Kind)
			}
			if strings.Join(kinds, ",") != "received,classified,rule_applied" {
				t.Fatalf("history order = %v", kinds)
			}
		})
	}
}

func TestAgentCaseTimeout(t *testing.T) {
	slow := slowReader{}
	h := newAuthed(Options{Cases: slow, CaseTimeout: 20 * time.Millisecond, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	rec := httptest.NewRecorder()
	id := cases.DeterministicID(cases.SourceForm, "y")
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/agent/cases/"+id, nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d", rec.Code)
	}
}

type slowReader struct{}

func (slowReader) Get(ctx context.Context, _ string) (cases.Case, error) {
	<-ctx.Done()
	return cases.Case{}, ctx.Err()
}
func (slowReader) ListHistory(context.Context, string) ([]cases.HistoryEntry, error) { return nil, nil }
func (slowReader) List(ctx context.Context, _ *cases.Status, _ int) ([]cases.Case, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (slowReader) UpdateStatus(context.Context, string, int, cases.Status, time.Time) (cases.Case, error) {
	return cases.Case{}, nil
}
func (slowReader) AppendHistory(context.Context, cases.HistoryEntry) error { return nil }
