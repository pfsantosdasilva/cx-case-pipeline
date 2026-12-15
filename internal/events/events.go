// Package events turns cx-bus events delivered through SQS into cases: an
// incident.detected becomes a proactive case, a handoff.requested a handoff
// case. Both then follow the normal pipeline (classification by the worker).
package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aws/aws-lambda-go/events"

	"github.com/PaulinhoEletron/cx-case-pipeline/contracts"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/intake"
)

// DefaultTimeout bounds the store and enqueue calls of one event.
const DefaultTimeout = 3 * time.Second

// Event names (EventBridge detail-type) and their expected sources.
const (
	IncidentDetected = "incident.detected"
	HandoffRequested = "handoff.requested"
)

var sources = map[string]string{
	IncidentDetected: "cx.incident-service",
	HandoffRequested: "cx.chat-handoff",
}

// Envelope is the EventBridge event as delivered to an SQS target.
type Envelope struct {
	ID         string          `json:"id"`
	Source     string          `json:"source"`
	DetailType string          `json:"detail-type"`
	Detail     json.RawMessage `json:"detail"`
}

// Handler consumes SQS batches of EventBridge envelopes.
type Handler struct {
	Repo    cases.Repository
	Queue   intake.Enqueuer
	Now     cases.Clock   // default time.Now
	Timeout time.Duration // per event, default DefaultTimeout
	Logger  *slog.Logger  // default slog.Default
}

// Handle processes every record. Invalid or unknown events are logged and
// dropped (retrying cannot fix them); transient errors are reported as batch
// item failures so SQS redelivers them and moves them to the DLQ after
// maxReceiveCount.
func (h *Handler) Handle(ctx context.Context, ev events.SQSEvent) (events.SQSEventResponse, error) {
	log := h.Logger
	if log == nil {
		log = slog.Default()
	}
	failures := []events.SQSBatchItemFailure{}
	for _, m := range ev.Records {
		if err := h.process(ctx, log, m); err != nil {
			log.WarnContext(ctx, "event failed, will be retried", "message_id", m.MessageId, "error", err.Error())
			failures = append(failures, events.SQSBatchItemFailure{ItemIdentifier: m.MessageId})
		}
	}
	return events.SQSEventResponse{BatchItemFailures: failures}, nil
}

func (h *Handler) process(ctx context.Context, log *slog.Logger, m events.SQSMessage) error {
	c, err := Map([]byte(m.Body), h.Now)
	if err != nil {
		log.ErrorContext(ctx, "dropping event", "message_id", m.MessageId, "reason", err.Error())
		return nil
	}
	timeout := h.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := intake.Store(cctx, h.Repo, h.Queue, log.With("message_id", m.MessageId), c)
	if err != nil {
		return err
	}
	if res.Duplicate {
		log.InfoContext(ctx, "duplicate event", "case_id", c.ID)
	}
	return nil
}

// errInvalid marks events that must be dropped, not retried.
var errInvalid = errors.New("invalid event")

// Map validates an EventBridge envelope and builds the case it stands for.
// The case ID derives from detail.event_id, which producers keep stable for
// the same fact. The envelope id is not used: EventBridge assigns a new one on
// every PutEvents call, so a producer retry would otherwise open a second case.
func Map(body []byte, now cases.Clock) (cases.Case, error) {
	var env Envelope
	if err := json.Unmarshal(body, &env); err != nil {
		return cases.Case{}, fmt.Errorf("%w: not a JSON envelope: %w", errInvalid, err)
	}
	want, known := sources[env.DetailType]
	if !known {
		return cases.Case{}, fmt.Errorf("%w: unknown detail-type %q", errInvalid, env.DetailType)
	}
	if env.Source != want {
		return cases.Case{}, fmt.Errorf("%w: unexpected source %q for %s", errInvalid, env.Source, env.DetailType)
	}
	if err := contracts.Validate(env.DetailType, env.Detail); err != nil {
		return cases.Case{}, fmt.Errorf("%w: %w", errInvalid, err)
	}
	var key struct {
		EventID string `json:"event_id"`
	}
	if err := json.Unmarshal(env.Detail, &key); err != nil {
		return cases.Case{}, fmt.Errorf("%w: %w", errInvalid, err)
	}
	if strings.TrimSpace(key.EventID) == "" {
		return cases.Case{}, fmt.Errorf("%w: missing event_id", errInvalid)
	}
	if now == nil {
		now = time.Now
	}
	in := cases.NewInput{
		ID:     cases.DeterministicID(cases.SourceEvent, env.DetailType+":"+key.EventID),
		Source: cases.SourceEvent,
	}
	switch env.DetailType {
	case IncidentDetected:
		var d struct {
			IncidentID string   `json:"incident_id"`
			Service    string   `json:"service"`
			Severity   string   `json:"severity"`
			Summary    string   `json:"summary"`
			DetectedAt string   `json:"detected_at"`
			AccountIDs []string `json:"account_ids"`
		}
		if err := json.Unmarshal(env.Detail, &d); err != nil {
			return cases.Case{}, fmt.Errorf("%w: %w", errInvalid, err)
		}
		in.ExternalRef = d.IncidentID
		in.Subject = truncate(fmt.Sprintf("[Incident %s] %s: %s", d.Severity, d.Service, d.Summary), cases.MaxSubjectLen)
		body := fmt.Sprintf("Proactive case from incident %s on %s (severity %s, detected %s).\n%s",
			d.IncidentID, d.Service, d.Severity, d.DetectedAt, d.Summary)
		if len(d.AccountIDs) > 0 {
			body += "\nAffected accounts: " + strings.Join(d.AccountIDs, ", ")
		}
		in.Body = truncate(body, cases.MaxBodyRunes)
	case HandoffRequested:
		var d struct {
			ConversationID string `json:"conversation_id"`
			AccountID      string `json:"account_id"`
			Message        string `json:"message"`
			Reason         string `json:"reason"`
		}
		if err := json.Unmarshal(env.Detail, &d); err != nil {
			return cases.Case{}, fmt.Errorf("%w: %w", errInvalid, err)
		}
		in.ExternalRef = d.ConversationID
		in.Subject = truncate("Handoff from chat: "+firstLine(d.Message), cases.MaxSubjectLen)
		body := fmt.Sprintf("Chat handoff for account %s (conversation %s).\n%s", d.AccountID, d.ConversationID, d.Message)
		if d.Reason != "" {
			body += "\nReason: " + d.Reason
		}
		in.Body = truncate(body, cases.MaxBodyRunes)
	}
	c, err := cases.New(in, now, nil)
	if err != nil {
		return cases.Case{}, fmt.Errorf("%w: %w", errInvalid, err)
	}
	return c, nil
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

// truncate cuts s to at most n runes.
func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
