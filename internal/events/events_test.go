package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"

	"github.com/pfsantosdasilva/cx-case-pipeline/contracts"
	"github.com/pfsantosdasilva/cx-case-pipeline/internal/cases"
	"github.com/pfsantosdasilva/cx-case-pipeline/internal/store/memory"
)

var t0 = time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)

func now() time.Time { return t0 }

func sample(t *testing.T, name string) json.RawMessage {
	t.Helper()
	b, err := contracts.FS.ReadFile("events/samples/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func envelope(t *testing.T, id, source, detailType string, detail json.RawMessage) string {
	t.Helper()
	b, err := json.Marshal(Envelope{ID: id, Source: source, DetailType: detailType, Detail: detail})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestMap(t *testing.T) {
	inc := sample(t, "incident.detected")
	hand := sample(t, "handoff.requested")
	badDetail := json.RawMessage(`{"event_id":"x"}`)
	tests := []struct {
		name    string
		body    string
		wantErr string
		check   func(t *testing.T, c cases.Case)
	}{
		{"valid incident", envelope(t, "e1", "cx.incident-service", IncidentDetected, inc), "", func(t *testing.T, c cases.Case) {
			if c.Source != cases.SourceEvent || c.ExternalRef != "INC-1001" ||
				!strings.Contains(c.Subject, "payments-api") || !strings.Contains(c.Body, "ACC-1, ACC-2") {
				t.Fatalf("case = %+v", c)
			}
		}},
		{"valid handoff", envelope(t, "e2", "cx.chat-handoff", HandoffRequested, hand), "", func(t *testing.T, c cases.Case) {
			if c.Source != cases.SourceEvent || c.ExternalRef != "conv-42" ||
				!strings.Contains(c.Body, "charged twice") || !strings.Contains(c.Body, "ACC-1") {
				t.Fatalf("case = %+v", c)
			}
		}},
		{"unknown detail-type", envelope(t, "e3", "cx.case-pipeline", "case.resolved", inc), "unknown detail-type", nil},
		{"wrong source", envelope(t, "e4", "evil.source", IncidentDetected, inc), "unexpected source", nil},
		{"schema-invalid detail", envelope(t, "e5", "cx.incident-service", IncidentDetected, badDetail), "invalid event", nil},
		{"blank event_id", envelope(t, "e6", "cx.chat-handoff", HandoffRequested, json.RawMessage(
			`{"event_id":"  ","conversation_id":"c","account_id":"A","message":"m","requested_at":"2026-12-08T10:05:00Z"}`)), "missing event_id", nil},
		{"not json", "nope", "not a JSON envelope", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, err := Map([]byte(tc.body), now)
			if tc.wantErr != "" {
				if err == nil || !errors.Is(err, errInvalid) || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			tc.check(t, c)
		})
	}
}

// A producer re-sending the same fact gets a new envelope id from EventBridge
// but keeps detail.event_id: it must map to the same case.
func TestMapCaseIDFromDetailEventID(t *testing.T) {
	inc := sample(t, "incident.detected")
	other := json.RawMessage(strings.Replace(string(inc), `"evt-0001"`, `"evt-other"`, 1))
	id := func(envID string, detail json.RawMessage) string {
		t.Helper()
		c, err := Map([]byte(envelope(t, envID, "cx.incident-service", IncidentDetected, detail)), now)
		if err != nil {
			t.Fatal(err)
		}
		return c.ID
	}
	if a, b := id("envelope-1", inc), id("envelope-2", inc); a != b {
		t.Fatalf("same event_id, new envelope id: case %s != %s", a, b)
	}
	if a, b := id("envelope-1", inc), id("envelope-1", other); a == b {
		t.Fatalf("different event_id mapped to the same case %s", a)
	}
}

func TestMapLongTextIsTruncated(t *testing.T) {
	d := fmt.Sprintf(`{"event_id":"e","conversation_id":"c","account_id":"A","message":%q,"requested_at":"2026-12-08T10:05:00Z"}`,
		strings.Repeat("x", 4900))
	c, err := Map([]byte(envelope(t, "e", "cx.chat-handoff", HandoffRequested, json.RawMessage(d))), now)
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(c.Subject)) > cases.MaxSubjectLen || len([]rune(c.Body)) > cases.MaxBodyRunes {
		t.Fatalf("subject %d body %d runes", len([]rune(c.Subject)), len([]rune(c.Body)))
	}
}

type fakeQueue struct {
	ids []string
	err error
}

func (q *fakeQueue) Enqueue(_ context.Context, id string) error {
	if q.err != nil {
		return q.err
	}
	q.ids = append(q.ids, id)
	return nil
}

// failingRepo fails Create with a transient error.
type failingRepo struct {
	cases.Repository
	err error
}

func (f failingRepo) Create(context.Context, cases.Case) error { return f.err }

func records(bodies ...string) events.SQSEvent {
	var ev events.SQSEvent
	for i, b := range bodies {
		ev.Records = append(ev.Records, events.SQSMessage{MessageId: fmt.Sprintf("m%d", i), Body: b})
	}
	return ev
}

func newHandler(repo cases.Repository, q *fakeQueue) *Handler {
	return &Handler{Repo: repo, Queue: q, Now: now, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func TestHandle(t *testing.T) {
	inc := envelope(t, "e1", "cx.incident-service", IncidentDetected, sample(t, "incident.detected"))
	hand := envelope(t, "e2", "cx.chat-handoff", HandoffRequested, sample(t, "handoff.requested"))
	invalid := envelope(t, "e3", "cx.incident-service", IncidentDetected, json.RawMessage(`{}`))
	unknown := envelope(t, "e4", "x", "other.thing", json.RawMessage(`{}`))

	t.Run("creates and enqueues, drops invalid without failing", func(t *testing.T) {
		repo, q := memory.New(), &fakeQueue{}
		resp, err := newHandler(repo, q).Handle(context.Background(), records(inc, hand, invalid, unknown))
		if err != nil || len(resp.BatchItemFailures) != 0 {
			t.Fatalf("resp = %+v, err = %v", resp, err)
		}
		if len(q.ids) != 2 {
			t.Fatalf("enqueued %v", q.ids)
		}
		for _, id := range q.ids {
			if _, err := repo.Get(context.Background(), id); err != nil {
				t.Fatalf("case %s: %v", id, err)
			}
		}
	})

	t.Run("duplicate event id gives one case", func(t *testing.T) {
		repo, q := memory.New(), &fakeQueue{}
		h := newHandler(repo, q)
		for i := 0; i < 3; i++ {
			if resp, err := h.Handle(context.Background(), records(inc)); err != nil || len(resp.BatchItemFailures) != 0 {
				t.Fatalf("resp = %+v, err = %v", resp, err)
			}
		}
		if len(q.ids) == 0 || q.ids[0] != q.ids[len(q.ids)-1] {
			t.Fatalf("enqueued %v", q.ids)
		}
		list, err := repo.List(context.Background(), nil, 10)
		if err != nil || len(list) != 1 {
			t.Fatalf("cases = %+v, err = %v", list, err)
		}
	})

	t.Run("transient store error is a batch item failure", func(t *testing.T) {
		repo := failingRepo{Repository: memory.New(), err: errors.New("dynamo down")}
		resp, err := newHandler(repo, &fakeQueue{}).Handle(context.Background(), records(invalid, inc))
		if err != nil || len(resp.BatchItemFailures) != 1 || resp.BatchItemFailures[0].ItemIdentifier != "m1" {
			t.Fatalf("resp = %+v, err = %v", resp, err)
		}
	})

	t.Run("enqueue error is a batch item failure", func(t *testing.T) {
		resp, err := newHandler(memory.New(), &fakeQueue{err: errors.New("sqs down")}).Handle(context.Background(), records(inc))
		if err != nil || len(resp.BatchItemFailures) != 1 {
			t.Fatalf("resp = %+v, err = %v", resp, err)
		}
	})
}
