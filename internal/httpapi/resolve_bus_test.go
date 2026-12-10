package httpapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/PaulinhoEletron/cx-case-pipeline/contracts"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/bus"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/bus/bustest"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/store/memory"
)

type recordingQueue struct {
	ids []string
	err error
}

func (q *recordingQueue) Enqueue(_ context.Context, id string) error {
	q.ids = append(q.ids, id)
	return q.err
}

func busAPI(repo *memory.Repo, pub *bustest.Publisher, q *recordingQueue) http.Handler {
	lg := slog.New(slog.NewJSONHandler(io.Discard, nil))
	return newAuthed(Options{
		Cases: repo, Logger: lg, Requeue: q,
		Relay: &bus.Relay{Outbox: repo, Publisher: pub, Logger: lg},
	})
}

func TestResolvePublishesCaseResolved(t *testing.T) {
	repo, pub, q := memory.New(), &bustest.Publisher{}, &recordingQueue{}
	c := seedAt(t, repo, cases.StatusHumanQueue)
	h := busAPI(repo, pub, q)

	for i := 0; i < 2; i++ { // the repeat call must not publish again
		if rec := postResolve(h, c.ID, `{"resolution":"refund issued"}`, nil); rec.Code != http.StatusOK {
			t.Fatalf("code = %d body = %s", rec.Code, rec.Body)
		}
	}
	if pub.Count(bus.CaseResolved) != 1 || len(q.ids) != 0 {
		t.Fatalf("published = %d, requeued = %v", pub.Count(bus.CaseResolved), q.ids)
	}
	if err := contracts.Validate(bus.CaseResolved, pub.Events[0].Detail); err != nil {
		t.Fatal(err)
	}
	if items, _ := repo.ListOutbox(t.Context(), c.ID); len(items) != 0 {
		t.Fatalf("outbox not empty: %v", items)
	}
}

func TestResolvePublishFailureStillSucceedsAndRequeues(t *testing.T) {
	repo, pub, q := memory.New(), &bustest.Publisher{Fail: true}, &recordingQueue{}
	c := seedAt(t, repo, cases.StatusHumanQueue)
	h := busAPI(repo, pub, q)

	if rec := postResolve(h, c.ID, `{"resolution":"done"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("code = %d body = %s", rec.Code, rec.Body)
	}
	if len(q.ids) != 1 || q.ids[0] != c.ID {
		t.Fatalf("requeued = %v", q.ids)
	}
	if items, _ := repo.ListOutbox(t.Context(), c.ID); len(items) != 1 {
		t.Fatalf("outbox = %v", items)
	}

	// The queue is down too: still 200, the event stays pending.
	q.err = errors.New("sqs down")
	if rec := postResolve(h, c.ID, `{"resolution":"done"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("repeat code = %d", rec.Code)
	}

	// A repeat call once the bus is back flushes the pending event.
	pub.SetFail(false)
	if rec := postResolve(h, c.ID, `{"resolution":"done"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("repeat code = %d", rec.Code)
	}
	if pub.Count(bus.CaseResolved) != 1 {
		t.Fatalf("published = %d", pub.Count(bus.CaseResolved))
	}
}

func TestResolveNotResolvableStagesNothing(t *testing.T) {
	repo, pub, q := memory.New(), &bustest.Publisher{}, &recordingQueue{}
	c := seedCase(t, repo) // status received: cannot be resolved
	h := busAPI(repo, pub, q)
	if rec := postResolve(h, c.ID, `{"resolution":"x"}`, nil); rec.Code != http.StatusConflict {
		t.Fatalf("code = %d", rec.Code)
	}
	if items, _ := repo.ListOutbox(t.Context(), c.ID); len(items) != 0 || len(pub.Events) != 0 {
		t.Fatalf("outbox = %v published = %v", items, pub.Events)
	}
}
