package classify

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/ratelimit"
)

type countingClassifier struct{ calls int }

func (c *countingClassifier) Classify(context.Context, Input) (Result, error) {
	c.calls++
	return Result{Category: CategoryOther, Urgency: UrgencyLow, Confidence: 1}, nil
}

type failingLimiter struct{}

func (failingLimiter) Allow(context.Context, string) (bool, time.Duration, error) {
	return false, 0, errors.New("dynamo down")
}

func TestQuota(t *testing.T) {
	newQ := func(global, perSource int) (*Quota, *countingClassifier) {
		next := &countingClassifier{}
		return &Quota{
			Next:      next,
			Global:    &ratelimit.Memory{Limit: global, Window: 24 * time.Hour},
			PerSource: &ratelimit.Memory{Limit: perSource, Window: 24 * time.Hour},
		}, next
	}
	call := func(q *Quota, src cases.Source) error {
		_, err := q.Classify(t.Context(), Input{Source: src})
		return err
	}

	t.Run("under and at the limit", func(t *testing.T) {
		q, next := newQ(2, 2)
		for i := 0; i < 2; i++ {
			if err := call(q, cases.SourceForm); err != nil {
				t.Fatalf("call %d: %v", i, err)
			}
		}
		if err := call(q, cases.SourceForm); !errors.Is(err, ErrQuotaExceeded) {
			t.Fatalf("over limit: %v", err)
		}
		if next.calls != 2 {
			t.Fatalf("next called %d times, want 2", next.calls)
		}
	})
	t.Run("per source cap leaves the other source usable", func(t *testing.T) {
		q, _ := newQ(10, 1)
		if err := call(q, cases.SourceForm); err != nil {
			t.Fatal(err)
		}
		if err := call(q, cases.SourceForm); !errors.Is(err, ErrQuotaExceeded) {
			t.Fatalf("form over: %v", err)
		}
		if err := call(q, cases.SourceWebhook); err != nil {
			t.Fatalf("webhook: %v", err)
		}
	})
	t.Run("global cap", func(t *testing.T) {
		q, _ := newQ(1, 5)
		_ = call(q, cases.SourceForm)
		if err := call(q, cases.SourceWebhook); !errors.Is(err, ErrQuotaExceeded) {
			t.Fatalf("global over: %v", err)
		}
	})
	t.Run("store failure is transient and skips the call", func(t *testing.T) {
		next := &countingClassifier{}
		q := &Quota{Next: next, Global: failingLimiter{}, PerSource: failingLimiter{}}
		err := call(q, cases.SourceForm)
		if err == nil || errors.Is(err, ErrQuotaExceeded) || next.calls != 0 {
			t.Fatalf("err=%v calls=%d", err, next.calls)
		}
	})
}

func TestParseModelText(t *testing.T) {
	const j = `{"category":"other","urgency":"low","confidence":0.5}`
	for name, in := range map[string]string{"plain": j, "padded": "\n " + j + " \n", "fence": "```json\n" + j + "\n```", "bare fence": "```\n" + j + "```"} {
		if _, err := ParseModelText(in); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, in := range map[string]string{"prose": "Sure! " + j, "empty": "", "fence only": "``````"} {
		if _, err := ParseModelText(in); !errors.Is(err, ErrInvalidOutput) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestQuotaReserve(t *testing.T) {
	q := &Quota{Global: &ratelimit.Memory{Limit: 2, Window: 24 * time.Hour}}
	for i := 0; i < 2; i++ {
		if err := q.Reserve(t.Context(), cases.SourceForm); err != nil {
			t.Fatalf("reserve %d: %v", i, err)
		}
	}
	if err := q.Reserve(t.Context(), cases.SourceForm); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("over limit: %v", err)
	}
}
