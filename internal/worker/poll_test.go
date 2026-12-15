package worker

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"

	"github.com/pfsantosdasilva/cx-case-pipeline/internal/classify"
	"github.com/pfsantosdasilva/cx-case-pipeline/internal/store/memory"
)

type fakeSource struct {
	msgs    []events.SQSMessage
	deleted []string
}

func (f *fakeSource) Receive(context.Context, int32) ([]events.SQSMessage, error) { return f.msgs, nil }
func (f *fakeSource) Delete(_ context.Context, rh string) error {
	f.deleted = append(f.deleted, rh)
	return nil
}

func TestPollOnceDeletesOnlySuccessful(t *testing.T) {
	mem := memory.New()
	c := newCase(t, mem)
	bad := newCase(t, mem)
	cl := &perCaseClassifier{failFor: bad.ID}
	h := &Handler{Repo: mem, Classifier: cl, Now: func() time.Time { return t0 },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	src := &fakeSource{msgs: []events.SQSMessage{
		{MessageId: "ok", ReceiptHandle: "rh-ok", Body: `{"case_id":"` + c.ID + `"}`},
		{MessageId: "bad", ReceiptHandle: "rh-bad", Body: `{"case_id":"` + bad.ID + `"}`},
		{MessageId: "junk", ReceiptHandle: "rh-junk", Body: `x`},
	}}
	n, err := PollOnce(t.Context(), src, h, slog.New(slog.NewTextHandler(io.Discard, nil)), 0)
	if err != nil || n != 3 {
		t.Fatalf("n = %d, err = %v", n, err)
	}
	if len(src.deleted) != 2 || src.deleted[0] != "rh-ok" || src.deleted[1] != "rh-junk" {
		t.Fatalf("deleted = %v", src.deleted)
	}
}

type perCaseClassifier struct{ failFor string }

func (p *perCaseClassifier) Classify(_ context.Context, in classify.Input) (classify.Result, error) {
	if in.CaseID == p.failFor {
		return classify.Result{}, context.DeadlineExceeded
	}
	return okResult(), nil
}
