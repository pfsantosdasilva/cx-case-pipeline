package intake

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/store/memory"
)

var testSecret = []byte(strings.Repeat("x", 32)) // fake test value

type fakeQueue struct {
	mu   sync.Mutex
	ids  []string
	fail error
}

func (q *fakeQueue) Enqueue(_ context.Context, id string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.fail != nil {
		return q.fail
	}
	q.ids = append(q.ids, id)
	return nil
}

func (q *fakeQueue) count() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.ids)
}

type env struct {
	h    *Handler
	repo *memory.Repo
	q    *fakeQueue
	now  time.Time
}

func newEnv() *env {
	e := &env{repo: memory.New(), q: &fakeQueue{}, now: time.Unix(1_800_000_000, 0)}
	e.h = &Handler{
		Repo: e.repo, Queue: e.q, Secret: testSecret,
		Now:    func() time.Time { return e.now },
		Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
	}
	return e
}

const goodBody = `{"external_ref":"T-1","subject":"Hello","body":"Where is my order?","customer_email":"a@example.com"}`

func (e *env) post(body string, mutate func(*http.Request)) *httptest.ResponseRecorder {
	ts := strconv.FormatInt(e.now.Unix(), 10)
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/webhooks/cases", strings.NewReader(body))
	req.Header.Set(HeaderTimestamp, ts)
	req.Header.Set(HeaderSignature, Sign(testSecret, ts, []byte(body)))
	if mutate != nil {
		mutate(req)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	return m
}

func TestNewCaseAndDuplicate(t *testing.T) {
	e := newEnv()
	rec := e.post(goodBody, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("first code = %d, body %s", rec.Code, rec.Body)
	}
	id, _ := decode(t, rec)["id"].(string)
	if id == "" || e.q.count() != 1 {
		t.Fatalf("id %q, enqueued %d", id, e.q.count())
	}
	if _, err := e.repo.Get(context.Background(), id); err != nil {
		t.Fatal(err)
	}

	hist, err := e.repo.ListHistory(context.Background(), id)
	if err != nil || len(hist) != 1 || hist[0].Kind != cases.KindReceived || hist[0].Actor != cases.ActorSystem ||
		hist[0].Data["source"] != "webhook" || hist[0].Data["subject"] != "Hello" || hist[0].Data["body_preview"] != "Where is my order?" {
		t.Fatalf("history = %+v, err %v", hist, err)
	}

	// Case moved on: the duplicate must not enqueue again.
	if _, err := e.repo.UpdateStatus(context.Background(), id, 1, cases.StatusClassified, e.now); err != nil {
		t.Fatal(err)
	}
	rec = e.post(goodBody, nil)
	m := decode(t, rec)
	if rec.Code != http.StatusOK || m["id"] != id || m["duplicate"] != true {
		t.Fatalf("duplicate: %d %v", rec.Code, m)
	}
	if e.q.count() != 1 {
		t.Fatalf("enqueued %d, want 1", e.q.count())
	}
}

func TestDuplicateStillReceivedReenqueues(t *testing.T) {
	e := newEnv()
	e.q.fail = errors.New("sqs down")
	if rec := e.post(goodBody, nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code = %d", rec.Code)
	}
	e.q.fail = nil
	rec := e.post(goodBody, nil)
	m := decode(t, rec)
	if rec.Code != http.StatusOK || m["duplicate"] != true || e.q.count() != 1 {
		t.Fatalf("retry: %d %v enqueued %d", rec.Code, m, e.q.count())
	}
	id, _ := m["id"].(string)
	if hist, err := e.repo.ListHistory(context.Background(), id); err != nil || len(hist) != 1 {
		t.Fatalf("retry must keep exactly one received entry: %+v, %v", hist, err)
	}
}

func TestRejections(t *testing.T) {
	big := `{"external_ref":"x","subject":"s","body":"` + strings.Repeat("a", MaxBodyBytes) + `"}`
	tests := []struct {
		name   string
		body   string
		mutate func(*http.Request)
		want   int
	}{
		{name: "no signature headers", body: goodBody, mutate: func(r *http.Request) { r.Header.Del(HeaderSignature); r.Header.Del(HeaderTimestamp) }, want: 401},
		{name: "bad signature", body: goodBody, mutate: func(r *http.Request) { r.Header.Set(HeaderSignature, "sha256=00") }, want: 401},
		{name: "stale timestamp", body: goodBody, mutate: func(r *http.Request) {
			ts := "1700000000"
			r.Header.Set(HeaderTimestamp, ts)
			r.Header.Set(HeaderSignature, Sign(testSecret, ts, []byte(goodBody)))
		}, want: 401},
		{name: "too large", body: big, want: 413},
		{name: "not json", body: `nope`, want: 400},
		{name: "unknown field", body: `{"external_ref":"a","subject":"s","body":"b","extra":1}`, want: 400},
		{name: "trailing data", body: goodBody + `{}`, want: 400},
		{name: "missing external_ref", body: `{"subject":"s","body":"b"}`, want: 400},
		{name: "missing subject", body: `{"external_ref":"a","body":"b"}`, want: 400},
		{name: "bad email", body: `{"external_ref":"a","subject":"s","body":"b","customer_email":"nope"}`, want: 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv()
			rec := e.post(tt.body, tt.mutate)
			if rec.Code != tt.want {
				t.Fatalf("code = %d, want %d, body %s", rec.Code, tt.want, rec.Body)
			}
			if e.q.count() != 0 {
				t.Fatal("must not enqueue")
			}
			if _, ok := decode(t, rec)["error"]; !ok {
				t.Fatalf("no error shape: %s", rec.Body)
			}
		})
	}
}

func TestEnqueueFailure503(t *testing.T) {
	e := newEnv()
	e.q.fail = errors.New("boom")
	rec := e.post(goodBody, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "boom") {
		t.Fatal("internal error leaked")
	}
}
