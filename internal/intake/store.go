package intake

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
)

// Result is the outcome of Store.
type Result struct {
	Status    cases.Status
	Duplicate bool
}

// Store creates c idempotently (the case ID is the idempotency key) and
// enqueues it. An error means a transient failure: the caller retries. A
// duplicate still in "received" may have lost its message earlier, so it is
// enqueued again; the worker is idempotent.
func Store(ctx context.Context, repo cases.Repository, q Enqueuer, log *slog.Logger, c cases.Case) (Result, error) {
	res := Result{Status: c.Status}
	switch err := repo.Create(ctx, c); {
	case err == nil:
	case errors.Is(err, cases.ErrAlreadyExists):
		existing, gerr := repo.Get(ctx, c.ID)
		if gerr != nil {
			return res, fmt.Errorf("load duplicate case: %w", gerr)
		}
		res = Result{Status: existing.Status, Duplicate: true}
		if existing.Status != cases.StatusReceived {
			return res, nil
		}
	default:
		return res, fmt.Errorf("create case: %w", err)
	}
	if err := repo.AppendHistory(ctx, receivedEntry(c)); err != nil && !errors.Is(err, cases.ErrAlreadyExists) {
		return res, fmt.Errorf("append received history: %w", err)
	}
	if err := q.Enqueue(ctx, c.ID); err != nil {
		return res, fmt.Errorf("enqueue case: %w", err)
	}
	if !res.Duplicate {
		log.Info("case accepted", "case_id", c.ID)
	}
	return res, nil
}

// store runs Store for an HTTP handler: on failure it logs, writes a 503 and
// returns ok=false.
func store(ctx context.Context, w http.ResponseWriter, repo cases.Repository, q Enqueuer, log *slog.Logger, c cases.Case) (res Result, ok bool) {
	res, err := Store(ctx, repo, q, log, c)
	if err != nil {
		log.Error("store case", "case_id", c.ID, "error", err.Error())
		fail(w, http.StatusServiceUnavailable, "unavailable", "Temporarily unavailable, retry")
		return res, false
	}
	return res, true
}

// previewRunes caps the message preview kept in the received history entry.
const previewRunes = 200

// receivedEntry is the first history entry of a case: where it came from and
// a short preview of the message. Its ID is derived from the case, so a retry
// finds it already there. The ID timestamp is one millisecond before the
// case's creation so that it always sorts before the worker's entries, which
// derive theirs from the same creation time.
func receivedEntry(c cases.Case) cases.HistoryEntry {
	body := []rune(c.Body)
	if len(body) > previewRunes {
		body = body[:previewRunes]
	}
	return cases.HistoryEntry{
		CaseID: c.ID,
		ID:     cases.DeterministicEntryID(c.CreatedAt.Add(-time.Millisecond), c.ID, cases.KindReceived),
		At:     c.CreatedAt,
		Kind:   cases.KindReceived,
		Actor:  cases.ActorSystem,
		Data:   map[string]string{"source": string(c.Source), "subject": c.Subject, "body_preview": string(body)},
	}
}
