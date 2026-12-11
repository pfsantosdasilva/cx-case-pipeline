// Package bus announces case events on cx-bus. Events go through an outbox
// kept in the cases table: an event is staged (with a deterministic event_id)
// before the state change it describes, published afterwards, and removed from
// the outbox only after the bus accepted it. A failed publish therefore leaves
// the item pending for the next flush, and a retry reuses the same event_id.
package bus

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"
	"unicode/utf8"

	"github.com/PaulinhoEletron/cx-case-pipeline/contracts"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
)

// Source is the EventBridge source of every event this service publishes.
const Source = "cx.case-pipeline"

// Detail types.
const (
	CaseClassified = "case.classified"
	CaseResolved   = "case.resolved"
)

// ErrInvalidEvent marks a detail that violates its contract (a bug, not retryable).
var ErrInvalidEvent = errors.New("event does not match its contract")

// DefaultTimeout bounds one publish call.
const DefaultTimeout = 3 * time.Second

// Publisher puts one event on the bus. detail is the JSON detail object.
type Publisher interface {
	Publish(ctx context.Context, detailType string, detail []byte) error
}

// Pending is an outbox item: an event staged for a case.
type Pending struct {
	CaseID     string
	DetailType string
	Detail     []byte
	// StagedAt is when the item was staged (set by Relay.Stage; the store
	// fills it in when zero). ListStaleOutbox returns it.
	StagedAt time.Time
}

// Outbox stores pending events next to the case.
type Outbox interface {
	// PutOutbox stages p. An existing item for the same case and detail type
	// is kept as it is (the first staged event wins), without error.
	PutOutbox(ctx context.Context, p Pending, expiresAt time.Time) error
	ListOutbox(ctx context.Context, caseID string) ([]Pending, error)
	DeleteOutbox(ctx context.Context, caseID, detailType string) error
	// ListStaleOutbox returns items staged before olderThan across all cases,
	// oldest first, at most limit.
	ListStaleOutbox(ctx context.Context, olderThan time.Time, limit int) ([]Pending, error)
}

// EventID is stable for a case and detail type, so every attempt to announce
// the same fact carries the same ID and consumers can dedupe.
func EventID(caseID, detailType string) string { return caseID + ":" + detailType }

// ClassifiedDetail builds the case.classified detail.
func ClassifiedDetail(caseID, category, urgency string, confidence float64, action string, at time.Time) ([]byte, error) {
	return json.Marshal(map[string]any{
		"event_id": EventID(caseID, CaseClassified), "case_id": caseID, "category": category,
		"urgency": urgency, "confidence": confidence, "action": action,
		"classified_at": at.UTC().Format(time.RFC3339),
	})
}

// ResolvedDetail builds the case.resolved detail. The contract caps
// resolved_by at 100 and resolution at 1000 characters; longer values are cut.
func ResolvedDetail(caseID, resolvedBy, resolution string, at time.Time) ([]byte, error) {
	return json.Marshal(map[string]any{
		"event_id": EventID(caseID, CaseResolved), "case_id": caseID,
		"resolved_by": truncate(resolvedBy, 100), "resolution": truncate(resolution, 1000),
		"resolved_at": at.UTC().Format(time.RFC3339),
	})
}

func truncate(s string, runes int) string {
	if utf8.RuneCountInString(s) <= runes {
		return s
	}
	return string([]rune(s)[:runes])
}

// Relay stages events in the outbox and flushes them to the bus. The zero
// value of a nil *Relay is a no-op, so callers need no nil checks.
type Relay struct {
	Outbox    Outbox
	Publisher Publisher
	Timeout   time.Duration // per publish, default DefaultTimeout
	Logger    *slog.Logger
	Now       cases.Clock
}

func (r *Relay) log() *slog.Logger {
	if r.Logger != nil {
		return r.Logger
	}
	return slog.Default()
}

// Stage validates detail against the contract and writes it to the outbox.
// Call it before the state change the event announces. A contract violation
// is a bug: it is logged and returned, and nothing reaches the outbox.
func (r *Relay) Stage(ctx context.Context, caseID, detailType string, detail []byte) error {
	if r == nil {
		return nil
	}
	if err := contracts.Validate(detailType, detail); err != nil {
		r.log().ErrorContext(ctx, "event does not match its contract, not staged", "case_id", caseID, "detail_type", detailType, "error", err.Error())
		return fmt.Errorf("%w: %s: %w", ErrInvalidEvent, detailType, err)
	}
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	staged := now()
	if err := r.Outbox.PutOutbox(ctx, Pending{CaseID: caseID, DetailType: detailType, Detail: detail, StagedAt: staged}, staged.Add(cases.TTL)); err != nil {
		return fmt.Errorf("stage %s: %w", detailType, err)
	}
	return nil
}

// Flush publishes every pending event of the case and deletes each one the bus
// accepted. It stops at the first failure (the item stays pending). status is
// the case's current status: a staged case.resolved is held back until the
// case really is resolved (the state change may have lost a race or crashed).
func (r *Relay) Flush(ctx context.Context, caseID string, status cases.Status) error {
	if r == nil {
		return nil
	}
	items, err := r.Outbox.ListOutbox(ctx, caseID)
	if err != nil {
		return fmt.Errorf("list outbox: %w", err)
	}
	for _, it := range items {
		if it.DetailType == CaseResolved && status != cases.StatusResolved {
			continue
		}
		if err := r.publish(ctx, it); err != nil {
			return err
		}
	}
	return nil
}

// publish validates, publishes and deletes one outbox item. A contract
// violation is logged and skipped (nil), like in Flush.
func (r *Relay) publish(ctx context.Context, it Pending) error {
	if err := contracts.Validate(it.DetailType, it.Detail); err != nil {
		r.log().ErrorContext(ctx, "pending event does not match its contract, skipped", "case_id", it.CaseID, "detail_type", it.DetailType, "error", err.Error())
		return nil
	}
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	pctx, cancel := context.WithTimeout(ctx, timeout)
	err := r.Publisher.Publish(pctx, it.DetailType, it.Detail)
	cancel()
	if err != nil {
		return fmt.Errorf("publish %s: %w", it.DetailType, err)
	}
	if err := r.Outbox.DeleteOutbox(ctx, it.CaseID, it.DetailType); err != nil {
		return fmt.Errorf("delete outbox %s: %w", it.DetailType, err)
	}
	r.log().InfoContext(ctx, "event published", "case_id", it.CaseID, "detail_type", it.DetailType)
	return nil
}

// StatusLookup returns a case's current status.
type StatusLookup func(ctx context.Context, caseID string) (cases.Status, error)

// Sweep re-publishes outbox items staged before olderThan (at most limit),
// for events whose case was never flushed again. A staged case.resolved is
// held back until status(caseID) says the case is resolved (status may be nil
// to skip that check). One failing item does not stop the others. It returns
// the number published and the joined errors; failures are logged without
// bodies. event_ids are deterministic, so republishing is idempotent.
func (r *Relay) Sweep(ctx context.Context, olderThan time.Time, limit int, status StatusLookup) (int, error) {
	if r == nil {
		return 0, nil
	}
	items, err := r.Outbox.ListStaleOutbox(ctx, olderThan, limit)
	if err != nil {
		return 0, fmt.Errorf("list stale outbox: %w", err)
	}
	var errs []error
	n := 0
	for _, it := range items {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			break
		}
		if it.DetailType == CaseResolved && status != nil {
			st, err := status(ctx, it.CaseID)
			if err != nil {
				r.log().WarnContext(ctx, "sweep: case status lookup failed", "case_id", it.CaseID, "detail_type", it.DetailType, "error", err.Error())
				errs = append(errs, fmt.Errorf("status of %s: %w", it.CaseID, err))
				continue
			}
			if st != cases.StatusResolved {
				continue
			}
		}
		if err := r.publish(ctx, it); err != nil {
			r.log().WarnContext(ctx, "sweep: event not published, left pending", "case_id", it.CaseID, "detail_type", it.DetailType, "error", err.Error())
			errs = append(errs, fmt.Errorf("%s %s: %w", it.CaseID, it.DetailType, err))
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}

// Discard drops a staged event, e.g. when the state change it announced did
// not happen. Best effort: a leftover item expires with the case.
func (r *Relay) Discard(ctx context.Context, caseID, detailType string) {
	if r == nil {
		return
	}
	if err := r.Outbox.DeleteOutbox(ctx, caseID, detailType); err != nil {
		r.log().WarnContext(ctx, "could not discard staged event", "case_id", caseID, "detail_type", detailType, "error", err.Error())
	}
}

// Envelope is the EventBridge-style event the local adapter writes to SQS.
type Envelope struct {
	Version    string          `json:"version"`
	ID         string          `json:"id"`
	Source     string          `json:"source"`
	DetailType string          `json:"detail-type"`
	Time       string          `json:"time"`
	Detail     json.RawMessage `json:"detail"`
}

// NewEnvelope wraps detail the way EventBridge delivers it to a target.
func NewEnvelope(detailType string, detail []byte, now time.Time) (Envelope, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return Envelope{}, errors.New("read random bytes: " + err.Error())
	}
	return Envelope{
		Version: "0", ID: hex.EncodeToString(id[:]), Source: Source, DetailType: detailType,
		Time: now.UTC().Format(time.RFC3339), Detail: detail,
	}, nil
}
