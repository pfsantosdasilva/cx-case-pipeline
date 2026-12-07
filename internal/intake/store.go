package intake

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
)

// result is the outcome of store.
type result struct {
	Status    cases.Status
	Duplicate bool
}

// store creates c idempotently (the case ID is the idempotency key) and
// enqueues it. On failure it writes a 503 and returns ok=false. A duplicate
// still in "received" may have lost its message earlier, so it is enqueued
// again; the worker is idempotent.
func store(ctx context.Context, w http.ResponseWriter, repo cases.Repository, q Enqueuer, log *slog.Logger, c cases.Case) (res result, ok bool) {
	res.Status = c.Status
	switch err := repo.Create(ctx, c); {
	case err == nil:
	case errors.Is(err, cases.ErrAlreadyExists):
		existing, gerr := repo.Get(ctx, c.ID)
		if gerr != nil {
			log.Error("load duplicate case", "case_id", c.ID, "error", gerr.Error())
			fail(w, http.StatusServiceUnavailable, "unavailable", "Temporarily unavailable, retry")
			return res, false
		}
		res = result{Status: existing.Status, Duplicate: true}
		if existing.Status != cases.StatusReceived {
			return res, true
		}
	default:
		log.Error("create case", "case_id", c.ID, "error", err.Error())
		fail(w, http.StatusServiceUnavailable, "unavailable", "Temporarily unavailable, retry")
		return res, false
	}
	if err := repo.AppendHistory(ctx, receivedEntry(c)); err != nil && !errors.Is(err, cases.ErrAlreadyExists) {
		log.Error("append received history", "case_id", c.ID, "error", err.Error())
		fail(w, http.StatusServiceUnavailable, "unavailable", "Temporarily unavailable, retry")
		return res, false
	}
	if err := q.Enqueue(ctx, c.ID); err != nil {
		log.Error("enqueue case", "case_id", c.ID, "error", err.Error())
		fail(w, http.StatusServiceUnavailable, "unavailable", "Temporarily unavailable, retry")
		return res, false
	}
	if !res.Duplicate {
		log.Info("case accepted", "case_id", c.ID)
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
