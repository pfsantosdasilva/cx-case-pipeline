// Package worker holds the SQS consumer logic of the worker Lambda.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/aws/aws-lambda-go/events"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/bus"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/classify"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/rules"
)

// DefaultClassifyTimeout bounds one classifier call.
const DefaultClassifyTimeout = 10 * time.Second

// DefaultDeadlineMargin is the time kept free before the Lambda deadline.
const DefaultDeadlineMargin = 2 * time.Second

// errDeadline marks a message that was not attempted because the batch
// context has too little time left. It is retried without touching the case.
var errDeadline = errors.New("not enough time left in the invocation")

// DefaultMaxReceiveCount matches maxReceiveCount of the queue's redrive policy.
const DefaultMaxReceiveCount = 3

// Handler classifies cases from SQS batches and reports per-message failures.
type Handler struct {
	Repo       cases.Repository
	Classifier classify.Classifier
	Now        cases.Clock   // defaults to time.Now
	Timeout    time.Duration // per classifier call; defaults to DefaultClassifyTimeout
	// MaxReceiveCount is the queue's maxReceiveCount; on the last delivery a
	// transient classifier error sends the case to the human queue instead of
	// leaving it in `received` once the message reaches the DLQ.
	MaxReceiveCount int // defaults to DefaultMaxReceiveCount
	Logger          *slog.Logger
	// Relay announces case.classified on the bus (outbox + publish). Nil disables it.
	Relay *bus.Relay
	// DeadlineMargin is kept free before the invocation deadline; a message is
	// not started when less than Timeout+DeadlineMargin remains. Defaults to
	// DefaultDeadlineMargin.
	DeadlineMargin time.Duration
	// Wall is the clock used for deadline checks; defaults to time.Now.
	Wall func() time.Time
}

type messageBody struct {
	CaseID string `json:"case_id"`
}

// Handle processes every record. Per-message problems never return an error:
// transient ones go in BatchItemFailures so SQS redelivers them (and moves
// them to the DLQ after maxReceiveCount); permanent ones are logged and dropped.
func (h *Handler) Handle(ctx context.Context, ev events.SQSEvent) (events.SQSEventResponse, error) {
	logger := h.Logger
	if logger == nil {
		logger = slog.Default()
	}
	failures := []events.SQSBatchItemFailure{}
	skipped := 0
	for _, m := range ev.Records {
		if err := h.processMessage(ctx, logger, m); err != nil {
			if errors.Is(err, errDeadline) {
				skipped++
				failures = append(failures, events.SQSBatchItemFailure{ItemIdentifier: m.MessageId})
				continue
			}
			logger.WarnContext(ctx, "message failed, will be retried", "message_id", m.MessageId, "error", err.Error())
			failures = append(failures, events.SQSBatchItemFailure{ItemIdentifier: m.MessageId})
		}
	}
	if skipped > 0 {
		logger.WarnContext(ctx, "messages skipped, not enough time before the invocation deadline", "skipped", skipped)
	}
	return events.SQSEventResponse{BatchItemFailures: failures}, nil
}

// callTimeout returns the timeout for one classifier call. ok is false when
// less than timeout+margin remains before the context deadline, so the call
// must not start. Without a deadline the configured timeout is used.
func (h *Handler) callTimeout(ctx context.Context) (time.Duration, bool) {
	timeout := h.Timeout
	if timeout <= 0 {
		timeout = DefaultClassifyTimeout
	}
	dl, has := ctx.Deadline()
	if !has {
		return timeout, true
	}
	margin := h.DeadlineMargin
	if margin <= 0 {
		margin = DefaultDeadlineMargin
	}
	wall := time.Now
	if h.Wall != nil {
		wall = h.Wall
	}
	remaining := dl.Sub(wall()) - margin
	if remaining < timeout {
		return 0, false
	}
	return timeout, true
}

func (h *Handler) now() time.Time {
	if h.Now != nil {
		return h.Now().UTC()
	}
	return time.Now().UTC()
}

// processMessage returns nil when the message is done (including dropped)
// and an error when it must be retried.
func (h *Handler) processMessage(ctx context.Context, logger *slog.Logger, m events.SQSMessage) error {
	var body messageBody
	if err := json.Unmarshal([]byte(m.Body), &body); err != nil || body.CaseID == "" {
		logger.ErrorContext(ctx, "dropping message with bad body", "message_id", m.MessageId)
		return nil
	}
	logger = logger.With("message_id", m.MessageId, "case_id", body.CaseID)

	c, err := h.Repo.Get(ctx, body.CaseID)
	switch {
	case errors.Is(err, cases.ErrNotFound):
		logger.ErrorContext(ctx, "dropping message for unknown case")
		return nil
	case err != nil:
		return fmt.Errorf("load case: %w", err)
	}
	if c.Status == cases.StatusClassified {
		// A previous delivery classified the case but crashed before the rules ran.
		return h.resume(ctx, logger, c)
	}
	if c.Status != cases.StatusReceived {
		logger.InfoContext(ctx, "case already processed, skipping", "status", string(c.Status))
		// An earlier delivery (or the resolve API) may have left an event unpublished.
		return h.flush(ctx, c.ID, c.Status)
	}

	timeout, ok := h.callTimeout(ctx)
	if !ok {
		return errDeadline
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := h.Classifier.Classify(cctx, classify.Input{CaseID: c.ID, Subject: c.Subject, Body: c.Body, Source: c.Source})
	switch {
	case errors.Is(err, classify.ErrInvalidOutput):
		logger.WarnContext(ctx, "classifier output invalid, moving case to human queue", "error", err.Error())
		return h.toHumanQueue(ctx, logger, c, "classifier_invalid_output")
	case errors.Is(err, classify.ErrQuotaExceeded):
		logger.WarnContext(ctx, "classifier quota exceeded, moving case to human queue")
		return h.toHumanQueue(ctx, logger, c, "classifier_quota_exceeded")
	case errors.Is(err, classify.ErrUnavailable):
		logger.ErrorContext(ctx, "classifier unavailable, moving case to human queue", "error", err.Error())
		return h.toHumanQueue(ctx, logger, c, "classifier_unavailable")
	case err != nil:
		if h.lastAttempt(m) {
			logger.ErrorContext(ctx, "classifier failed on the last attempt, moving case to human queue", "error", err.Error())
			return h.toHumanQueue(ctx, logger, c, "classifier_retries_exhausted")
		}
		return fmt.Errorf("classify: %w", err)
	}

	data := map[string]string{
		"category":   string(res.Category),
		"urgency":    string(res.Urgency),
		"confidence": strconv.FormatFloat(res.Confidence, 'f', -1, 64),
	}
	if res.AccountID != "" {
		data["account_id"] = res.AccountID
	}
	if res.OrderID != "" {
		data["order_id"] = res.OrderID
	}
	classified, done, err := h.finish(ctx, logger, c, cases.StatusReceived, cases.KindClassified, cases.ActorAI, data,
		func(version int) (cases.Case, error) {
			return h.Repo.Classify(ctx, c.ID, version, string(res.Category), h.now())
		})
	if err != nil || !done {
		return err
	}
	return h.applyRules(ctx, logger, classified, res)
}

// resume applies the rules to a case that is already classified, rebuilding
// the classification from its history entry.
func (h *Handler) resume(ctx context.Context, logger *slog.Logger, c cases.Case) error {
	hist, err := h.Repo.ListHistory(ctx, c.ID)
	if err != nil {
		return fmt.Errorf("list history: %w", err)
	}
	for _, e := range hist {
		if e.Kind != cases.KindClassified {
			continue
		}
		res, err := resultFromEntry(e)
		if err != nil {
			logger.ErrorContext(ctx, "stored classification unusable, moving case to human queue", "error", err.Error())
			break
		}
		return h.applyRules(ctx, logger, c, res)
	}
	return h.toHumanQueue(ctx, logger, c, "classification_missing")
}

func resultFromEntry(e cases.HistoryEntry) (classify.Result, error) {
	conf, err := strconv.ParseFloat(e.Data["confidence"], 64)
	if err != nil {
		return classify.Result{}, fmt.Errorf("confidence: %w", err)
	}
	res := classify.Result{
		Category:   classify.Category(e.Data["category"]),
		Urgency:    classify.Urgency(e.Data["urgency"]),
		Confidence: conf,
		AccountID:  e.Data["account_id"],
		OrderID:    e.Data["order_id"],
	}
	return res, res.Validate()
}

// applyRules decides the action for a classified case, records it and moves
// the case to the matching status.
func (h *Handler) applyRules(ctx context.Context, logger *slog.Logger, c cases.Case, res classify.Result) error {
	d := rules.Decide(res)
	// Stage the event before the status change: a crash leaves it pending, and
	// the redelivered message publishes it (same event_id, never re-classified).
	detail, err := bus.ClassifiedDetail(c.ID, string(res.Category), string(res.Urgency), res.Confidence, string(d.Action), h.now())
	if err != nil {
		return fmt.Errorf("build case.classified: %w", err)
	}
	if err := h.Relay.Stage(ctx, c.ID, bus.CaseClassified, detail); err != nil {
		// A contract violation is a bug and retrying cannot fix it: log (done by
		// Stage) and carry on without the event. Store errors are retried.
		if !errors.Is(err, bus.ErrInvalidEvent) {
			return err
		}
	}
	data := map[string]string{
		"rule":          d.Rule,
		"action":        string(d.Action),
		"rules_version": rules.Version,
		"reason":        d.Reason,
		"to":            string(d.Status()),
	}
	if d.Team != "" {
		data["team"] = d.Team
	}
	if d.Template != "" {
		data["template"] = d.Template
	}
	_, _, err = h.finish(ctx, logger, c, cases.StatusClassified, cases.KindRuleApplied, cases.ActorRules, data,
		func(version int) (cases.Case, error) {
			return h.Repo.UpdateStatus(ctx, c.ID, version, d.Status(), h.now())
		})
	if err != nil {
		return err
	}
	return h.flush(ctx, c.ID, d.Status())
}

// flush publishes the pending events of a case; an error makes SQS redeliver.
func (h *Handler) flush(ctx context.Context, caseID string, status cases.Status) error {
	if err := h.Relay.Flush(ctx, caseID, status); err != nil {
		return fmt.Errorf("flush outbox: %w", err)
	}
	return nil
}

func (h *Handler) lastAttempt(m events.SQSMessage) bool {
	limit := h.MaxReceiveCount
	if limit <= 0 {
		limit = DefaultMaxReceiveCount
	}
	n, err := strconv.Atoi(m.Attributes["ApproximateReceiveCount"])
	return err == nil && n >= limit
}

func (h *Handler) toHumanQueue(ctx context.Context, logger *slog.Logger, c cases.Case, reason string) error {
	_, _, err := h.finish(ctx, logger, c, c.Status, cases.KindStatusChanged, cases.ActorSystem,
		map[string]string{"reason": reason, "to": string(cases.StatusHumanQueue)},
		func(version int) (cases.Case, error) {
			return h.Repo.UpdateStatus(ctx, c.ID, version, cases.StatusHumanQueue, h.now())
		})
	return err
}

// finish appends the history entry (its ID is derived from the case, so a
// retry finds it already there) and then applies the state change. A version
// conflict or invalid transition means another delivery got there first: the
// call is then a no-op (done is false) unless the case is still in status from.
func (h *Handler) finish(ctx context.Context, logger *slog.Logger, c cases.Case, from cases.Status, kind, actor string,
	data map[string]string, update func(version int) (cases.Case, error)) (updated cases.Case, done bool, err error) {
	now := h.now()
	err = h.Repo.AppendHistory(ctx, cases.HistoryEntry{
		CaseID: c.ID,
		ID:     cases.DeterministicEntryID(c.UpdatedAt, c.ID, kind),
		At:     now, Kind: kind, Actor: actor, Data: data,
	})
	if err != nil && !errors.Is(err, cases.ErrAlreadyExists) {
		return cases.Case{}, false, fmt.Errorf("append history: %w", err)
	}
	updated, err = update(c.Version)
	switch {
	case err == nil:
		logger.InfoContext(ctx, "case processed", "status", string(updated.Status), "category", updated.Category, "kind", kind)
		return updated, true, nil
	case errors.Is(err, cases.ErrConflict), errors.Is(err, cases.ErrInvalidTransition):
		cur, gerr := h.Repo.Get(ctx, c.ID)
		if gerr != nil {
			return cases.Case{}, false, fmt.Errorf("reload case after %w: %w", err, gerr)
		}
		if cur.Status != from {
			logger.InfoContext(ctx, "case moved concurrently, skipping", "status", string(cur.Status))
			return cases.Case{}, false, nil
		}
		return cases.Case{}, false, fmt.Errorf("update case: %w", err)
	default:
		return cases.Case{}, false, fmt.Errorf("update case: %w", err)
	}
}
