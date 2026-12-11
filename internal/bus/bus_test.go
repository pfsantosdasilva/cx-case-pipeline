package bus_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/eventbridge"
	ebtypes "github.com/aws/aws-sdk-go-v2/service/eventbridge/types"

	"github.com/PaulinhoEletron/cx-case-pipeline/contracts"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/bus"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/bus/bustest"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/store/memory"
)

var at = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func TestDetailsValidateAgainstContract(t *testing.T) {
	long := make([]rune, 3000)
	for i := range long {
		long[i] = 'x'
	}
	cl, err := bus.ClassifiedDetail("C1", "billing", "high", 0.9, "route", at)
	if err != nil {
		t.Fatal(err)
	}
	rs, err := bus.ResolvedDetail("C1", string(long), string(long), at) // over the contract caps: cut
	if err != nil {
		t.Fatal(err)
	}
	for name, d := range map[string][]byte{bus.CaseClassified: cl, bus.CaseResolved: rs} {
		if err := contracts.Validate(name, d); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	var m map[string]any
	_ = json.Unmarshal(cl, &m)
	if m["event_id"] != "C1:case.classified" {
		t.Errorf("event_id = %v", m["event_id"])
	}
}

func TestStageRejectsInvalidDetail(t *testing.T) {
	repo := memory.New()
	r := &bus.Relay{Outbox: repo, Publisher: &bustest.Publisher{}}
	err := r.Stage(context.Background(), "C1", bus.CaseClassified, []byte(`{"case_id":"C1"}`))
	if !errors.Is(err, bus.ErrInvalidEvent) {
		t.Fatalf("err = %v", err)
	}
	if items, _ := repo.ListOutbox(context.Background(), "C1"); len(items) != 0 {
		t.Fatalf("invalid event reached the outbox: %v", items)
	}
}

func TestFlush(t *testing.T) {
	ctx := context.Background()
	resolved, _ := bus.ResolvedDetail("C1", "agent", "done", at)
	classified, _ := bus.ClassifiedDetail("C1", "billing", "low", 0.9, "human", at)
	tests := []struct {
		name        string
		status      cases.Status
		fail        bool
		wantErr     bool
		wantPub     int
		wantPending int
	}{
		{name: "publishes and clears", status: cases.StatusResolved, wantPub: 2},
		{name: "resolved is held back until the case is resolved", status: cases.StatusHumanQueue, wantPub: 1, wantPending: 1},
		{name: "failure keeps the outbox", status: cases.StatusResolved, fail: true, wantErr: true, wantPending: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo, pub := memory.New(), &bustest.Publisher{Fail: tt.fail}
			r := &bus.Relay{Outbox: repo, Publisher: pub}
			for dt, d := range map[string][]byte{bus.CaseResolved: resolved, bus.CaseClassified: classified} {
				if err := r.Stage(ctx, "C1", dt, d); err != nil {
					t.Fatal(err)
				}
			}
			err := r.Flush(ctx, "C1", tt.status)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v", err)
			}
			items, _ := repo.ListOutbox(ctx, "C1")
			if len(pub.Events) != tt.wantPub || len(items) != tt.wantPending {
				t.Fatalf("published %d pending %d", len(pub.Events), len(items))
			}
		})
	}
}

func TestStageKeepsFirstEvent(t *testing.T) {
	ctx := context.Background()
	repo := memory.New()
	r := &bus.Relay{Outbox: repo, Publisher: &bustest.Publisher{}}
	d1, _ := bus.ClassifiedDetail("C1", "billing", "low", 0.9, "human", at)
	d2, _ := bus.ClassifiedDetail("C1", "order", "high", 0.5, "route", at.Add(time.Hour))
	for _, d := range [][]byte{d1, d2} {
		if err := r.Stage(ctx, "C1", bus.CaseClassified, d); err != nil {
			t.Fatal(err)
		}
	}
	items, _ := repo.ListOutbox(ctx, "C1")
	if len(items) != 1 || string(items[0].Detail) != string(d1) {
		t.Fatalf("items = %v", items)
	}
}

func TestNilRelayIsNoop(t *testing.T) {
	var r *bus.Relay
	if err := r.Stage(context.Background(), "C1", bus.CaseResolved, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.Flush(context.Background(), "C1", cases.StatusResolved); err != nil {
		t.Fatal(err)
	}
	r.Discard(context.Background(), "C1", bus.CaseResolved)
}

type fakeEB struct {
	out *eventbridge.PutEventsOutput
	err error
	in  *eventbridge.PutEventsInput
}

func (f *fakeEB) PutEvents(_ context.Context, in *eventbridge.PutEventsInput, _ ...func(*eventbridge.Options)) (*eventbridge.PutEventsOutput, error) {
	f.in = in
	return f.out, f.err
}

func TestEventBridgePublish(t *testing.T) {
	code, msg := "InternalFailure", "boom"
	tests := []struct {
		name    string
		fake    *fakeEB
		wantErr bool
	}{
		{name: "ok", fake: &fakeEB{out: &eventbridge.PutEventsOutput{}}},
		{name: "call error", fake: &fakeEB{err: errors.New("timeout")}, wantErr: true},
		{name: "failed entry", wantErr: true, fake: &fakeEB{out: &eventbridge.PutEventsOutput{
			FailedEntryCount: 1, Entries: []ebtypes.PutEventsResultEntry{{ErrorCode: &code, ErrorMessage: &msg}}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &bus.EventBridge{API: tt.fake, BusName: "cx-bus"}
			err := p.Publish(context.Background(), bus.CaseResolved, []byte(`{"a":1}`))
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v", err)
			}
			e := tt.fake.in.Entries[0]
			if *e.EventBusName != "cx-bus" || *e.Source != bus.Source || *e.DetailType != bus.CaseResolved || *e.Detail != `{"a":1}` {
				t.Fatalf("entry = %+v", e)
			}
		})
	}
}

func TestNewEnvelope(t *testing.T) {
	env, err := bus.NewEnvelope(bus.CaseClassified, []byte(`{"x":1}`), at)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(env)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m["source"] != bus.Source || m["detail-type"] != bus.CaseClassified || m["id"] == "" || m["detail"] == nil {
		t.Fatalf("envelope = %s", b)
	}
}

// flakyPublisher fails for one case only.
type flakyPublisher struct {
	bustest.Publisher
	failCase string
}

func (f *flakyPublisher) Publish(ctx context.Context, dt string, d []byte) error {
	var m struct {
		CaseID string `json:"case_id"`
	}
	_ = json.Unmarshal(d, &m)
	if m.CaseID == f.failCase {
		return errors.New("bus unavailable")
	}
	return f.Publisher.Publish(ctx, dt, d)
}

func TestSweep(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	stage := func(r *bus.Relay, at time.Time, id string) {
		t.Helper()
		r.Now = func() time.Time { return at }
		d, _ := bus.ClassifiedDetail(id, "billing", "low", 0.9, "human", at)
		if err := r.Stage(ctx, id, bus.CaseClassified, d); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("one failing item does not stop the others", func(t *testing.T) {
		repo, pub := memory.New(), &flakyPublisher{failCase: "C2"}
		r := &bus.Relay{Outbox: repo, Publisher: pub}
		stage(r, now.Add(-10*time.Minute), "C1")
		stage(r, now.Add(-9*time.Minute), "C2")
		stage(r, now.Add(-8*time.Minute), "C3")
		stage(r, now.Add(-30*time.Second), "C4") // too fresh
		n, err := r.Sweep(ctx, now.Add(-2*time.Minute), 100, nil)
		if n != 2 || err == nil {
			t.Fatalf("n = %d, err = %v", n, err)
		}
		if pub.Count(bus.CaseClassified) != 2 {
			t.Fatalf("published %d", pub.Count(bus.CaseClassified))
		}
		left, _ := repo.ListStaleOutbox(ctx, now.Add(time.Hour), 100)
		if len(left) != 2 || left[0].CaseID != "C2" || left[1].CaseID != "C4" {
			t.Fatalf("left = %v", left)
		}
	})

	t.Run("limit bounds a run, oldest first", func(t *testing.T) {
		repo, pub := memory.New(), &bustest.Publisher{}
		r := &bus.Relay{Outbox: repo, Publisher: pub}
		stage(r, now.Add(-5*time.Minute), "C1")
		stage(r, now.Add(-10*time.Minute), "C2")
		n, err := r.Sweep(ctx, now, 1, nil)
		if n != 1 || err != nil {
			t.Fatalf("n = %d, err = %v", n, err)
		}
		left, _ := repo.ListStaleOutbox(ctx, now, 10)
		if len(left) != 1 || left[0].CaseID != "C1" {
			t.Fatalf("left = %v", left)
		}
	})

	t.Run("resolved is held back until the case is resolved", func(t *testing.T) {
		repo, pub := memory.New(), &bustest.Publisher{}
		r := &bus.Relay{Outbox: repo, Publisher: pub, Now: func() time.Time { return now.Add(-time.Hour) }}
		d, _ := bus.ResolvedDetail("C1", "agent", "done", at)
		if err := r.Stage(ctx, "C1", bus.CaseResolved, d); err != nil {
			t.Fatal(err)
		}
		open := func(context.Context, string) (cases.Status, error) { return cases.StatusHumanQueue, nil }
		if n, err := r.Sweep(ctx, now, 10, open); n != 0 || err != nil {
			t.Fatalf("n = %d, err = %v", n, err)
		}
		done := func(context.Context, string) (cases.Status, error) { return cases.StatusResolved, nil }
		if n, err := r.Sweep(ctx, now, 10, done); n != 1 || err != nil {
			t.Fatalf("n = %d, err = %v", n, err)
		}
	})
}

func TestNilRelaySweepIsNoop(t *testing.T) {
	var r *bus.Relay
	if n, err := r.Sweep(context.Background(), time.Now(), 1, nil); n != 0 || err != nil {
		t.Fatal(n, err)
	}
}
