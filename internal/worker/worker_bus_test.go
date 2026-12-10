package worker

import (
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"

	"github.com/PaulinhoEletron/cx-case-pipeline/contracts"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/bus"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/bus/bustest"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/classify"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/store/memory"
)

func busHandler(repo *memory.Repo, clf classify.Classifier, pub *bustest.Publisher) *Handler {
	lg := slog.New(slog.NewTextHandler(io.Discard, nil))
	return &Handler{
		Repo: repo, Classifier: clf, Now: func() time.Time { return t0 }, Logger: lg,
		Relay: &bus.Relay{Outbox: repo, Publisher: pub, Logger: lg},
	}
}

func TestClassifyPublishesOnceWithDeterministicID(t *testing.T) {
	repo, pub := memory.New(), &bustest.Publisher{}
	clf := &stubClassifier{res: okResult()}
	h := busHandler(repo, clf, pub)
	c := newCase(t, repo)

	for i := 0; i < 2; i++ { // the second delivery is a duplicate
		resp, err := h.Handle(t.Context(), events.SQSEvent{Records: []events.SQSMessage{caseMsg("m1", c.ID)}})
		if err != nil || len(resp.BatchItemFailures) != 0 {
			t.Fatalf("delivery %d: resp = %+v err = %v", i, resp, err)
		}
	}
	if clf.calls != 1 || pub.Count(bus.CaseClassified) != 1 {
		t.Fatalf("classifier calls = %d, published = %d", clf.calls, pub.Count(bus.CaseClassified))
	}
	d := pub.Events[0].Detail
	if err := contracts.Validate(bus.CaseClassified, d); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	_ = json.Unmarshal(d, &got)
	if got["event_id"] != bus.EventID(c.ID, bus.CaseClassified) || got["category"] != "billing" || got["action"] != "auto_reply" {
		t.Fatalf("detail = %s", d)
	}
	if items, _ := repo.ListOutbox(t.Context(), c.ID); len(items) != 0 {
		t.Fatalf("outbox not empty: %v", items)
	}
}

func TestPublishFailureKeepsOutboxAndRedeliveryFlushesWithoutReclassifying(t *testing.T) {
	repo, pub := memory.New(), &bustest.Publisher{Fail: true}
	clf := &stubClassifier{res: okResult()}
	h := busHandler(repo, clf, pub)
	c := newCase(t, repo)

	resp, _ := h.Handle(t.Context(), events.SQSEvent{Records: []events.SQSMessage{caseMsg("m1", c.ID)}})
	if ids := failedIDs(resp); len(ids) != 1 || ids[0] != "m1" {
		t.Fatalf("failures = %v", ids)
	}
	got, _ := repo.Get(t.Context(), c.ID)
	if got.Status != cases.StatusAutoReplied {
		t.Fatalf("status = %s: the decision must be saved even when the bus is down", got.Status)
	}
	if items, _ := repo.ListOutbox(t.Context(), c.ID); len(items) != 1 {
		t.Fatalf("outbox = %v", items)
	}

	pub.SetFail(false)
	resp, _ = h.Handle(t.Context(), events.SQSEvent{Records: []events.SQSMessage{caseMsg("m1", c.ID)}})
	if len(resp.BatchItemFailures) != 0 {
		t.Fatalf("failures = %v", failedIDs(resp))
	}
	if clf.calls != 1 || pub.Count(bus.CaseClassified) != 1 {
		t.Fatalf("classifier calls = %d, published = %d", clf.calls, pub.Count(bus.CaseClassified))
	}
	if items, _ := repo.ListOutbox(t.Context(), c.ID); len(items) != 0 {
		t.Fatalf("outbox not empty: %v", items)
	}
}

func TestRedeliveryFlushesPendingResolvedEvent(t *testing.T) {
	repo, pub := memory.New(), &bustest.Publisher{}
	h := busHandler(repo, &stubClassifier{res: okResult()}, pub)
	c := newCase(t, repo)
	c, _ = repo.UpdateStatus(t.Context(), c.ID, c.Version, cases.StatusHumanQueue, t0)
	c, _ = repo.UpdateStatus(t.Context(), c.ID, c.Version, cases.StatusResolved, t0)
	d, _ := bus.ResolvedDetail(c.ID, "agent", "done", t0)
	if err := h.Relay.Stage(t.Context(), c.ID, bus.CaseResolved, d); err != nil {
		t.Fatal(err)
	}
	resp, _ := h.Handle(t.Context(), events.SQSEvent{Records: []events.SQSMessage{caseMsg("m1", c.ID)}})
	if len(resp.BatchItemFailures) != 0 || pub.Count(bus.CaseResolved) != 1 {
		t.Fatalf("failures = %v, published = %d", failedIDs(resp), pub.Count(bus.CaseResolved))
	}
}

func TestHumanQueueFallbackPublishesNothing(t *testing.T) {
	repo, pub := memory.New(), &bustest.Publisher{}
	h := busHandler(repo, &stubClassifier{err: classify.ErrUnavailable}, pub)
	c := newCase(t, repo)
	_, _ = h.Handle(t.Context(), events.SQSEvent{Records: []events.SQSMessage{caseMsg("m1", c.ID)}})
	if len(pub.Events) != 0 {
		t.Fatalf("published = %v", pub.Events)
	}
}
