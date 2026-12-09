package worker

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/classify"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/rules"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/store/memory"
)

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

type stubClassifier struct {
	res   classify.Result
	err   error
	calls int
}

func (s *stubClassifier) Classify(context.Context, classify.Input) (classify.Result, error) {
	s.calls++
	return s.res, s.err
}

type blockingClassifier struct{}

func (blockingClassifier) Classify(ctx context.Context, _ classify.Input) (classify.Result, error) {
	<-ctx.Done()
	return classify.Result{}, ctx.Err()
}

// flakyRepo wraps a repository and fails selected calls.
type flakyRepo struct {
	cases.Repository
	getErr      error
	classifyErr error
	appendErr   error
	// beforeClassify runs once before Classify, to simulate a concurrent writer.
	beforeClassify func()
}

func (f *flakyRepo) Get(ctx context.Context, id string) (cases.Case, error) {
	if f.getErr != nil {
		return cases.Case{}, f.getErr
	}
	return f.Repository.Get(ctx, id)
}

func (f *flakyRepo) AppendHistory(ctx context.Context, e cases.HistoryEntry) error {
	if f.appendErr != nil {
		return f.appendErr
	}
	return f.Repository.AppendHistory(ctx, e)
}

func (f *flakyRepo) Classify(ctx context.Context, id string, v int, cat string, at time.Time) (cases.Case, error) {
	if f.beforeClassify != nil {
		f.beforeClassify()
		f.beforeClassify = nil
	}
	if f.classifyErr != nil {
		return cases.Case{}, f.classifyErr
	}
	return f.Repository.Classify(ctx, id, v, cat, at)
}

func newCase(t *testing.T, repo cases.Repository) cases.Case {
	t.Helper()
	c, err := cases.New(cases.NewInput{Source: cases.SourceForm, Subject: "Refund", Body: "Please refund ORD-1"},
		func() time.Time { return t0 }, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Create(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	return c
}

func msg(id, body string) events.SQSMessage { return events.SQSMessage{MessageId: id, Body: body} }

func caseMsg(id, caseID string) events.SQSMessage {
	return msg(id, fmt.Sprintf(`{"case_id":%q}`, caseID))
}

func okResult() classify.Result {
	return classify.Result{Category: classify.CategoryBilling, Urgency: classify.UrgencyMedium, Confidence: 0.85, OrderID: "ORD-1"}
}

func failedIDs(r events.SQSEventResponse) []string {
	ids := []string{}
	for _, f := range r.BatchItemFailures {
		ids = append(ids, f.ItemIdentifier)
	}
	return ids
}

func TestHandle(t *testing.T) {
	tests := []struct {
		name       string
		classifier classify.Classifier
		repoWrap   func(*memory.Repo, cases.Case) cases.Repository
		preset     func(t *testing.T, r *memory.Repo, c cases.Case)
		body       func(c cases.Case) string // default: the case message
		wantFailed bool
		wantStatus cases.Status
		wantCat    string
		wantHist   []string // history kinds
		wantCalls  int
		attempt    string // ApproximateReceiveCount
		wantReason string
	}{
		{
			name: "success", classifier: &stubClassifier{res: okResult()},
			wantStatus: cases.StatusAutoReplied, wantCat: "billing", wantHist: []string{cases.KindClassified, cases.KindRuleApplied}, wantCalls: 1,
		},
		{
			name: "classified without stored classification goes to human queue", classifier: &stubClassifier{res: okResult()},
			preset: func(t *testing.T, r *memory.Repo, c cases.Case) {
				if _, err := r.Classify(t.Context(), c.ID, 1, "order", t0); err != nil {
					t.Fatal(err)
				}
			},
			wantStatus: cases.StatusHumanQueue, wantCat: "order", wantHist: []string{cases.KindStatusChanged}, wantCalls: 0,
			wantReason: "classification_missing",
		},
		{
			name: "later status is skipped", classifier: &stubClassifier{res: okResult()},
			preset: func(t *testing.T, r *memory.Repo, c cases.Case) {
				if _, err := r.UpdateStatus(t.Context(), c.ID, 1, cases.StatusHumanQueue, t0); err != nil {
					t.Fatal(err)
				}
			},
			wantStatus: cases.StatusHumanQueue, wantCalls: 0,
		},
		{
			name: "invalid output goes to human queue", classifier: &stubClassifier{err: fmt.Errorf("%w: bad", classify.ErrInvalidOutput)},
			wantStatus: cases.StatusHumanQueue, wantHist: []string{cases.KindStatusChanged}, wantCalls: 1,
		},
		{
			name: "transient error is a batch failure", classifier: &stubClassifier{err: errors.New("throttled")},
			wantFailed: true, wantStatus: cases.StatusReceived, wantCalls: 1,
		},
		{
			name: "quota exceeded goes to human queue", classifier: &stubClassifier{err: fmt.Errorf("%w: daily", classify.ErrQuotaExceeded)},
			wantStatus: cases.StatusHumanQueue, wantHist: []string{cases.KindStatusChanged}, wantCalls: 1, wantReason: "classifier_quota_exceeded",
		},
		{
			name: "unavailable goes to human queue", classifier: &stubClassifier{err: fmt.Errorf("%w: denied", classify.ErrUnavailable)},
			wantStatus: cases.StatusHumanQueue, wantHist: []string{cases.KindStatusChanged}, wantCalls: 1, wantReason: "classifier_unavailable",
		},
		{
			name: "transient error on a middle attempt is retried", classifier: &stubClassifier{err: errors.New("throttled")},
			attempt: "2", wantFailed: true, wantStatus: cases.StatusReceived, wantCalls: 1,
		},
		{
			name: "transient error on the last attempt goes to human queue", classifier: &stubClassifier{err: errors.New("throttled")},
			attempt: "3", wantStatus: cases.StatusHumanQueue, wantHist: []string{cases.KindStatusChanged}, wantCalls: 1, wantReason: "classifier_retries_exhausted",
		},
		{
			name: "timeout is a batch failure", classifier: blockingClassifier{},
			wantFailed: true, wantStatus: cases.StatusReceived, wantCalls: -1,
		},
		{
			name: "bad body is dropped", classifier: &stubClassifier{res: okResult()},
			body:       func(cases.Case) string { return `not json` },
			wantStatus: cases.StatusReceived,
		},
		{
			name: "empty case id is dropped", classifier: &stubClassifier{res: okResult()},
			body:       func(cases.Case) string { return `{"case_id":""}` },
			wantStatus: cases.StatusReceived,
		},
		{
			name: "missing case is dropped", classifier: &stubClassifier{res: okResult()},
			body:       func(cases.Case) string { return `{"case_id":"01ARZ3NDEKTSV4RRFFQ69G5FAV"}` },
			wantStatus: cases.StatusReceived,
		},
		{
			name: "store read error is a batch failure", classifier: &stubClassifier{res: okResult()},
			repoWrap: func(r *memory.Repo, _ cases.Case) cases.Repository {
				return &flakyRepo{Repository: r, getErr: errors.New("dynamo down")}
			},
			wantFailed: true, wantStatus: cases.StatusReceived,
		},
		{
			name: "history write error is a batch failure", classifier: &stubClassifier{res: okResult()},
			repoWrap: func(r *memory.Repo, _ cases.Case) cases.Repository {
				return &flakyRepo{Repository: r, appendErr: errors.New("dynamo down")}
			},
			wantFailed: true, wantStatus: cases.StatusReceived, wantCalls: 1,
		},
		{
			name: "conflict because another delivery classified it", classifier: &stubClassifier{res: okResult()},
			repoWrap: func(r *memory.Repo, c cases.Case) cases.Repository {
				return &flakyRepo{Repository: r, beforeClassify: func() {
					_, _ = r.Classify(context.Background(), c.ID, 1, "billing", t0)
				}}
			},
			wantStatus: cases.StatusClassified, wantCat: "billing", wantHist: []string{cases.KindClassified}, wantCalls: 1,
		},
		{
			name: "conflict while still received is retried", classifier: &stubClassifier{res: okResult()},
			repoWrap: func(r *memory.Repo, _ cases.Case) cases.Repository {
				return &flakyRepo{Repository: r, classifyErr: cases.ErrConflict}
			},
			wantFailed: true, wantStatus: cases.StatusReceived, wantHist: []string{cases.KindClassified}, wantCalls: 1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mem := memory.New()
			c := newCase(t, mem)
			if tc.preset != nil {
				tc.preset(t, mem, c)
			}
			var repo cases.Repository = mem
			if tc.repoWrap != nil {
				repo = tc.repoWrap(mem, c)
			}
			body := fmt.Sprintf(`{"case_id":%q}`, c.ID)
			if tc.body != nil {
				body = tc.body(c)
			}
			h := &Handler{
				Repo: repo, Classifier: tc.classifier, Now: func() time.Time { return t0.Add(time.Minute) },
				Timeout: 20 * time.Millisecond, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			}
			m := msg("m1", body)
			if tc.attempt != "" {
				m.Attributes = map[string]string{"ApproximateReceiveCount": tc.attempt}
			}
			resp, err := h.Handle(t.Context(), events.SQSEvent{Records: []events.SQSMessage{m}})
			if err != nil {
				t.Fatalf("Handle returned error: %v", err)
			}
			if got := len(resp.BatchItemFailures) == 1; got != tc.wantFailed {
				t.Fatalf("failed = %v, want %v (%v)", got, tc.wantFailed, failedIDs(resp))
			}
			got, _ := mem.Get(t.Context(), c.ID)
			if got.Status != tc.wantStatus || got.Category != tc.wantCat {
				t.Fatalf("case = %s/%q, want %s/%q", got.Status, got.Category, tc.wantStatus, tc.wantCat)
			}
			hist, _ := mem.ListHistory(t.Context(), c.ID)
			kinds := []string{}
			for _, e := range hist {
				kinds = append(kinds, e.Kind)
			}
			if fmt.Sprint(kinds) != fmt.Sprint(append([]string{}, tc.wantHist...)) {
				t.Fatalf("history = %v, want %v", kinds, tc.wantHist)
			}
			if tc.wantReason != "" && (len(hist) != 1 || hist[0].Data["reason"] != tc.wantReason) {
				t.Fatalf("history = %+v, want reason %q", hist, tc.wantReason)
			}
			if sc, ok := tc.classifier.(*stubClassifier); ok && tc.wantCalls >= 0 && sc.calls != tc.wantCalls {
				t.Fatalf("classifier calls = %d, want %d", sc.calls, tc.wantCalls)
			}
		})
	}
}

func TestHandleClassifiedEntryData(t *testing.T) {
	mem := memory.New()
	c := newCase(t, mem)
	h := &Handler{Repo: mem, Classifier: &stubClassifier{res: okResult()}, Now: func() time.Time { return t0 },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if _, err := h.Handle(t.Context(), events.SQSEvent{Records: []events.SQSMessage{caseMsg("m1", c.ID)}}); err != nil {
		t.Fatal(err)
	}
	hist, _ := mem.ListHistory(t.Context(), c.ID)
	if len(hist) != 2 {
		t.Fatalf("history = %+v", hist)
	}
	e := hist[0]
	if e.Kind != cases.KindClassified {
		e = hist[1] // fixed clock: both entries share a timestamp
	}
	if e.Kind != cases.KindClassified || e.Actor != cases.ActorAI ||
		e.Data["category"] != "billing" || e.Data["urgency"] != "medium" || e.Data["confidence"] != "0.85" ||
		e.Data["order_id"] != "ORD-1" || e.Data["account_id"] != "" {
		t.Fatalf("entry = %+v", e)
	}
}

func TestHandleDuplicateDeliveryAndMixedBatch(t *testing.T) {
	mem := memory.New()
	a, b := newCase(t, mem), newCase(t, mem)
	cl := &stubClassifier{res: okResult()}
	h := &Handler{Repo: mem, Classifier: cl, Now: func() time.Time { return t0 },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ev := events.SQSEvent{Records: []events.SQSMessage{
		caseMsg("m1", a.ID), caseMsg("m2", a.ID), msg("m3", "garbage"), caseMsg("m4", b.ID),
	}}
	resp, err := h.Handle(t.Context(), ev)
	if err != nil || len(resp.BatchItemFailures) != 0 {
		t.Fatalf("resp = %+v, err = %v", resp, err)
	}
	if cl.calls != 2 {
		t.Fatalf("classifier calls = %d, want 2 (duplicate skipped)", cl.calls)
	}
	hist, _ := mem.ListHistory(t.Context(), a.ID)
	if len(hist) != 2 {
		t.Fatalf("history entries = %d, want 2 (classified + rule_applied)", len(hist))
	}
}

func TestHandleEmptyBatch(t *testing.T) {
	h := &Handler{Repo: memory.New(), Classifier: &stubClassifier{}}
	resp, err := h.Handle(t.Context(), events.SQSEvent{})
	if err != nil || resp.BatchItemFailures == nil || len(resp.BatchItemFailures) != 0 {
		t.Fatalf("resp = %#v, err = %v", resp, err)
	}
}

// ruleRepo fails UpdateStatus once, optionally after a concurrent writer moved the case.
type ruleRepo struct {
	cases.Repository
	beforeUpdate func()
	updateErr    error
}

func (f *ruleRepo) UpdateStatus(ctx context.Context, id string, v int, to cases.Status, at time.Time) (cases.Case, error) {
	if f.beforeUpdate != nil {
		f.beforeUpdate()
		f.beforeUpdate = nil
	}
	if f.updateErr != nil {
		return cases.Case{}, f.updateErr
	}
	return f.Repository.UpdateStatus(ctx, id, v, to, at)
}

func newHandler(repo cases.Repository, res classify.Result) (*Handler, *stubClassifier) {
	cl := &stubClassifier{res: res}
	clock := t0
	return &Handler{Repo: repo, Classifier: cl,
		Now:    func() time.Time { clock = clock.Add(time.Second); return clock },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}, cl
}

func TestHandleAppliesRules(t *testing.T) {
	tests := []struct {
		name       string
		res        classify.Result
		wantStatus cases.Status
		wantRule   string
		wantAction string
		wantKey    string // team or template key
		wantVal    string
	}{
		{"low confidence", classify.Result{Category: classify.CategoryBilling, Urgency: classify.UrgencyLow, Confidence: 0.5},
			cases.StatusHumanQueue, "low_confidence", "human", "", ""},
		{"outage", classify.Result{Category: classify.CategoryOutage, Urgency: classify.UrgencyHigh, Confidence: 0.9},
			cases.StatusRouted, "outage", "route", "team", "sre"},
		{"billing", classify.Result{Category: classify.CategoryBilling, Urgency: classify.UrgencyLow, Confidence: 0.9},
			cases.StatusAutoReplied, "known_billing", "auto_reply", "template", "billing_faq"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mem := memory.New()
			c := newCase(t, mem)
			h, _ := newHandler(mem, tc.res)
			resp, err := h.Handle(t.Context(), events.SQSEvent{Records: []events.SQSMessage{caseMsg("m1", c.ID)}})
			if err != nil || len(resp.BatchItemFailures) != 0 {
				t.Fatalf("resp = %+v, err = %v", resp, err)
			}
			got, _ := mem.Get(t.Context(), c.ID)
			if got.Status != tc.wantStatus {
				t.Fatalf("status = %s, want %s", got.Status, tc.wantStatus)
			}
			hist, _ := mem.ListHistory(t.Context(), c.ID)
			if len(hist) != 2 || hist[1].Kind != cases.KindRuleApplied || hist[1].Actor != cases.ActorRules {
				t.Fatalf("history = %+v", hist)
			}
			d := hist[1].Data
			if d["rule"] != tc.wantRule || d["action"] != tc.wantAction || d["rules_version"] != rules.Version ||
				d["reason"] == "" || d["to"] != string(tc.wantStatus) || (tc.wantKey != "" && d[tc.wantKey] != tc.wantVal) {
				t.Fatalf("rule_applied data = %v", d)
			}
		})
	}
}

func TestHandleResumesFromClassified(t *testing.T) {
	mem := memory.New()
	c := newCase(t, mem)
	// First delivery crashes between the classification and the rules.
	first, _ := newHandler(&ruleRepo{Repository: mem, updateErr: errors.New("crash")},
		classify.Result{Category: classify.CategoryOutage, Urgency: classify.UrgencyHigh, Confidence: 0.9})
	resp, _ := first.Handle(t.Context(), events.SQSEvent{Records: []events.SQSMessage{caseMsg("m1", c.ID)}})
	if len(resp.BatchItemFailures) != 1 {
		t.Fatalf("first delivery should fail, got %+v", resp)
	}
	if got, _ := mem.Get(t.Context(), c.ID); got.Status != cases.StatusClassified {
		t.Fatalf("status = %s, want classified", got.Status)
	}
	// Redelivery: the classifier must not be called again and the rules apply.
	second, cl := newHandler(mem, classify.Result{Category: classify.CategoryOther, Urgency: classify.UrgencyLow, Confidence: 0.1})
	resp, _ = second.Handle(t.Context(), events.SQSEvent{Records: []events.SQSMessage{caseMsg("m2", c.ID)}})
	if len(resp.BatchItemFailures) != 0 || cl.calls != 0 {
		t.Fatalf("resp = %+v, classifier calls = %d", resp, cl.calls)
	}
	got, _ := mem.Get(t.Context(), c.ID)
	hist, _ := mem.ListHistory(t.Context(), c.ID)
	if got.Status != cases.StatusRouted || len(hist) != 2 || hist[1].Data["team"] != "sre" {
		t.Fatalf("case = %s, history = %+v", got.Status, hist)
	}
	// A third delivery is a no-op.
	resp, _ = second.Handle(t.Context(), events.SQSEvent{Records: []events.SQSMessage{caseMsg("m3", c.ID)}})
	if hist, _ = mem.ListHistory(t.Context(), c.ID); len(resp.BatchItemFailures) != 0 || len(hist) != 2 {
		t.Fatalf("resp = %+v, history = %d", resp, len(hist))
	}
}

func TestHandleRulesVersionConflict(t *testing.T) {
	res := classify.Result{Category: classify.CategoryBilling, Urgency: classify.UrgencyLow, Confidence: 0.9}
	t.Run("another delivery moved the case", func(t *testing.T) {
		mem := memory.New()
		c := newCase(t, mem)
		repo := &ruleRepo{Repository: mem}
		repo.beforeUpdate = func() {
			cur, _ := mem.Get(context.Background(), c.ID)
			_, _ = mem.UpdateStatus(context.Background(), c.ID, cur.Version, cases.StatusRouted, t0)
		}
		h, _ := newHandler(repo, res)
		resp, _ := h.Handle(t.Context(), events.SQSEvent{Records: []events.SQSMessage{caseMsg("m1", c.ID)}})
		got, _ := mem.Get(t.Context(), c.ID)
		if len(resp.BatchItemFailures) != 0 || got.Status != cases.StatusRouted {
			t.Fatalf("resp = %+v, status = %s", resp, got.Status)
		}
	})
	t.Run("conflict while still classified is retried", func(t *testing.T) {
		mem := memory.New()
		c := newCase(t, mem)
		h, _ := newHandler(&ruleRepo{Repository: mem, updateErr: cases.ErrConflict}, res)
		resp, _ := h.Handle(t.Context(), events.SQSEvent{Records: []events.SQSMessage{caseMsg("m1", c.ID)}})
		got, _ := mem.Get(t.Context(), c.ID)
		if len(resp.BatchItemFailures) != 1 || got.Status != cases.StatusClassified {
			t.Fatalf("resp = %+v, status = %s", resp, got.Status)
		}
	})
}

// slowClassifier advances a fake wall clock on every call and records the
// deadline of the context it was given.
type slowClassifier struct {
	wall      *time.Time
	took      time.Duration
	res       classify.Result
	calls     int
	remaining []time.Duration
}

func (s *slowClassifier) Classify(ctx context.Context, _ classify.Input) (classify.Result, error) {
	s.calls++
	if dl, ok := ctx.Deadline(); ok {
		s.remaining = append(s.remaining, time.Until(dl))
	}
	*s.wall = s.wall.Add(s.took)
	return s.res, nil
}

func TestHandleDeadlineBudget(t *testing.T) {
	tests := []struct {
		name       string
		budget     time.Duration // time to the invocation deadline; 0 = no deadline
		wantCalls  int
		wantFailed []string
	}{
		{"no deadline behaves as before", 0, 3, []string{}},
		{"fits all calls", 40 * time.Second, 3, []string{}},
		{"deadline fits one call", 14 * time.Second, 1, []string{"m2", "m3"}},
		{"deadline fits none", 5 * time.Second, 0, []string{"m1", "m2", "m3"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := memory.New()
			base := time.Now()
			wall := base
			cl := &slowClassifier{wall: &wall, took: 10 * time.Second, res: okResult()}
			h := &Handler{Repo: repo, Classifier: cl, Timeout: 10 * time.Second, DeadlineMargin: 2 * time.Second,
				Wall: func() time.Time { return wall }, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
			var ev events.SQSEvent
			var ids []string
			for i := 1; i <= 3; i++ {
				c := newCase(t, repo)
				ids = append(ids, c.ID)
				ev.Records = append(ev.Records, caseMsg(fmt.Sprintf("m%d", i), c.ID))
				// Last delivery: a skipped message must still not go to the human queue.
				ev.Records[i-1].Attributes = map[string]string{"ApproximateReceiveCount": "3"}
			}
			ctx := t.Context()
			if tc.budget > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(ctx, base.Add(tc.budget))
				defer cancel()
			}
			resp, err := h.Handle(ctx, ev)
			if err != nil {
				t.Fatal(err)
			}
			if cl.calls != tc.wantCalls {
				t.Errorf("calls = %d, want %d", cl.calls, tc.wantCalls)
			}
			if got := failedIDs(resp); fmt.Sprint(got) != fmt.Sprint(tc.wantFailed) {
				t.Errorf("failed = %v, want %v", got, tc.wantFailed)
			}
			for i, id := range ids {
				c, err := repo.Get(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				if i >= tc.wantCalls && c.Status != cases.StatusReceived {
					t.Errorf("skipped case %d status = %s, want received (no fallback)", i+1, c.Status)
				}
				if i >= tc.wantCalls {
					hist, _ := repo.ListHistory(t.Context(), id)
					if len(hist) != 0 {
						t.Errorf("skipped case %d has %d history entries, want 0", i+1, len(hist))
					}
				}
			}
			for _, r := range cl.remaining {
				if r > 10*time.Second {
					t.Errorf("call context allowed %v, want <= 10s", r)
				}
			}
		})
	}
}
