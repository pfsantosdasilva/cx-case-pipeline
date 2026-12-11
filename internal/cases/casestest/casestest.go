// Package casestest holds the Repository contract test suite shared by every
// cases.Repository implementation.
package casestest

import (
	"context"
	"crypto/rand"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
)

// base is close to now so TTL sweeps (DynamoDB Local honours them) never
// delete test items mid-test.
var base = time.Now().UTC().Truncate(time.Millisecond)

func newCase(t *testing.T) cases.Case { return newCaseAt(t, base) }

func newCaseAt(t *testing.T, at time.Time) cases.Case {
	t.Helper()
	c, err := cases.New(cases.NewInput{
		Source: cases.SourceWebhook, Subject: "Late delivery", Body: "Where is my parcel?",
		CustomerEmail: "c@example.com", ExternalRef: "ext-1",
	}, func() time.Time { return at }, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func entry(t *testing.T, caseID string, at time.Time, kind string) cases.HistoryEntry {
	t.Helper()
	id, err := cases.NewID(at, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return cases.HistoryEntry{CaseID: caseID, ID: id, At: at, Kind: kind, Actor: cases.ActorSystem, Data: map[string]string{"k": "v"}}
}

// RunRepositoryTests runs the contract against repositories from newRepo.
// Each subtest gets a fresh repository.
func RunRepositoryTests(t *testing.T, newRepo func(t *testing.T) cases.Repository) {
	ctx := context.Background()
	run := func(name string, f func(t *testing.T, r cases.Repository)) {
		t.Run(name, func(t *testing.T) { f(t, newRepo(t)) })
	}

	run("create and get", func(t *testing.T, r cases.Repository) {
		c := newCase(t)
		if err := r.Create(ctx, c); err != nil {
			t.Fatal(err)
		}
		got, err := r.Get(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.ID != c.ID || got.Subject != c.Subject || got.Body != c.Body || got.Source != c.Source ||
			got.CustomerEmail != c.CustomerEmail || got.ExternalRef != c.ExternalRef ||
			got.Status != cases.StatusReceived || got.Version != 1 || got.Category != "" ||
			!got.CreatedAt.Equal(c.CreatedAt) || !got.UpdatedAt.Equal(c.UpdatedAt) {
			t.Fatalf("got %+v, want %+v", got, c)
		}
	})

	run("expires_at is created_at plus 24h", func(t *testing.T, r cases.Repository) {
		c := newCase(t)
		if err := r.Create(ctx, c); err != nil {
			t.Fatal(err)
		}
		got, _ := r.Get(ctx, c.ID)
		if !got.ExpiresAt.Equal(got.CreatedAt.Add(24 * time.Hour)) {
			t.Fatalf("expires %v, created %v", got.ExpiresAt, got.CreatedAt)
		}
	})

	run("create duplicate", func(t *testing.T, r cases.Repository) {
		c := newCase(t)
		if err := r.Create(ctx, c); err != nil {
			t.Fatal(err)
		}
		if err := r.Create(ctx, c); !errors.Is(err, cases.ErrAlreadyExists) {
			t.Fatalf("err = %v", err)
		}
	})

	run("create invalid", func(t *testing.T, r cases.Repository) {
		c := newCase(t)
		c.Subject = ""
		if err := r.Create(ctx, c); err == nil {
			t.Fatal("want validation error")
		}
	})

	run("get missing", func(t *testing.T, r cases.Repository) {
		id, _ := cases.NewID(base, rand.Reader)
		if _, err := r.Get(ctx, id); !errors.Is(err, cases.ErrNotFound) {
			t.Fatalf("err = %v", err)
		}
	})

	run("update status", func(t *testing.T, r cases.Repository) {
		c := newCase(t)
		_ = r.Create(ctx, c)
		at := base.Add(time.Minute)
		got, err := r.UpdateStatus(ctx, c.ID, 1, cases.StatusClassified, at)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != cases.StatusClassified || got.Version != 2 || !got.UpdatedAt.Equal(at) || !got.CreatedAt.Equal(c.CreatedAt) {
			t.Fatalf("got %+v", got)
		}
		again, _ := r.Get(ctx, c.ID)
		if again.Status != cases.StatusClassified || again.Version != 2 {
			t.Fatalf("stored %+v", again)
		}
	})

	run("update stale version", func(t *testing.T, r cases.Repository) {
		c := newCase(t)
		_ = r.Create(ctx, c)
		if _, err := r.UpdateStatus(ctx, c.ID, 1, cases.StatusClassified, base); err != nil {
			t.Fatal(err)
		}
		if _, err := r.UpdateStatus(ctx, c.ID, 1, cases.StatusRouted, base); !errors.Is(err, cases.ErrConflict) {
			t.Fatalf("err = %v", err)
		}
	})

	run("update invalid transition", func(t *testing.T, r cases.Repository) {
		c := newCase(t)
		_ = r.Create(ctx, c)
		if _, err := r.UpdateStatus(ctx, c.ID, 1, cases.StatusResolved, base); !errors.Is(err, cases.ErrInvalidTransition) {
			t.Fatalf("err = %v", err)
		}
		got, _ := r.Get(ctx, c.ID)
		if got.Status != cases.StatusReceived || got.Version != 1 {
			t.Fatalf("case changed: %+v", got)
		}
	})

	run("update missing", func(t *testing.T, r cases.Repository) {
		id, _ := cases.NewID(base, rand.Reader)
		if _, err := r.UpdateStatus(ctx, id, 1, cases.StatusClassified, base); !errors.Is(err, cases.ErrNotFound) {
			t.Fatalf("err = %v", err)
		}
	})

	run("classify sets category and status", func(t *testing.T, r cases.Repository) {
		c := newCase(t)
		_ = r.Create(ctx, c)
		at := base.Add(time.Minute)
		got, err := r.Classify(ctx, c.ID, 1, "billing", at)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != cases.StatusClassified || got.Category != "billing" || got.Version != 2 || !got.UpdatedAt.Equal(at) {
			t.Fatalf("got %+v", got)
		}
		again, _ := r.Get(ctx, c.ID)
		if again.Status != cases.StatusClassified || again.Category != "billing" || again.Version != 2 {
			t.Fatalf("stored %+v", again)
		}
	})

	run("classify stale version, wrong status, missing", func(t *testing.T, r cases.Repository) {
		c := newCase(t)
		_ = r.Create(ctx, c)
		if _, err := r.Classify(ctx, c.ID, 7, "billing", base); !errors.Is(err, cases.ErrConflict) {
			t.Fatalf("stale: err = %v", err)
		}
		if _, err := r.Classify(ctx, c.ID, 1, "billing", base); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Classify(ctx, c.ID, 2, "order", base); !errors.Is(err, cases.ErrInvalidTransition) {
			t.Fatalf("twice: err = %v", err)
		}
		got, _ := r.Get(ctx, c.ID)
		if got.Category != "billing" || got.Version != 2 {
			t.Fatalf("case changed: %+v", got)
		}
		id, _ := cases.NewID(base, rand.Reader)
		if _, err := r.Classify(ctx, id, 1, "billing", base); !errors.Is(err, cases.ErrNotFound) {
			t.Fatalf("missing: err = %v", err)
		}
	})

	run("full lifecycle", func(t *testing.T, r cases.Repository) {
		c := newCase(t)
		_ = r.Create(ctx, c)
		v := 1
		for _, to := range []cases.Status{cases.StatusClassified, cases.StatusRouted, cases.StatusResolved} {
			got, err := r.UpdateStatus(ctx, c.ID, v, to, base)
			if err != nil {
				t.Fatalf("to %s: %v", to, err)
			}
			v = got.Version
		}
		if _, err := r.UpdateStatus(ctx, c.ID, v, cases.StatusHumanQueue, base); !errors.Is(err, cases.ErrInvalidTransition) {
			t.Fatalf("leaving resolved: err = %v", err)
		}
	})

	run("concurrent resolve has one winner", func(t *testing.T, r cases.Repository) {
		c := newCase(t)
		_ = r.Create(ctx, c)
		if _, err := r.UpdateStatus(ctx, c.ID, 1, cases.StatusHumanQueue, base); err != nil {
			t.Fatal(err)
		}
		const n = 8
		errs := make([]error, n)
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[i] = r.UpdateStatus(ctx, c.ID, 2, cases.StatusResolved, base.Add(time.Second))
			}()
		}
		wg.Wait()
		wins := 0
		for _, err := range errs {
			switch {
			case err == nil:
				wins++
			case !errors.Is(err, cases.ErrConflict) && !errors.Is(err, cases.ErrInvalidTransition):
				t.Fatalf("unexpected err = %v", err)
			}
		}
		got, _ := r.Get(ctx, c.ID)
		if wins != 1 || got.Status != cases.StatusResolved || got.Version != 3 {
			t.Fatalf("wins = %d, case = %+v", wins, got)
		}
	})

	run("history append order duplicate", func(t *testing.T, r cases.Repository) {
		c := newCase(t)
		_ = r.Create(ctx, c)
		kinds := []string{cases.KindReceived, cases.KindClassified, cases.KindRuleApplied}
		var want []cases.HistoryEntry
		for i, k := range kinds {
			want = append(want, entry(t, c.ID, base.Add(time.Duration(i)*time.Second), k))
		}
		// append out of order: listing must still be oldest first
		for _, i := range []int{2, 0, 1} {
			if err := r.AppendHistory(ctx, want[i]); err != nil {
				t.Fatal(err)
			}
		}
		if err := r.AppendHistory(ctx, want[0]); !errors.Is(err, cases.ErrAlreadyExists) {
			t.Fatalf("duplicate err = %v", err)
		}
		// same ID with different content must not overwrite the first entry
		changed := want[0]
		changed.Kind, changed.Actor, changed.Data = cases.KindResolved, cases.ActorAI, map[string]string{"k": "other"}
		if err := r.AppendHistory(ctx, changed); !errors.Is(err, cases.ErrAlreadyExists) {
			t.Fatalf("overwrite err = %v", err)
		}
		got, err := r.ListHistory(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want) {
			t.Fatalf("got %d entries", len(got))
		}
		for i := range want {
			if got[i].ID != want[i].ID || got[i].Kind != want[i].Kind || got[i].Actor != want[i].Actor ||
				!got[i].At.Equal(want[i].At) || got[i].Data["k"] != "v" {
				t.Fatalf("entry %d = %+v, want %+v", i, got[i], want[i])
			}
		}
	})

	run("history is per case and empty when none", func(t *testing.T, r cases.Repository) {
		a, b := newCase(t), newCase(t)
		_ = r.Create(ctx, a)
		_ = r.Create(ctx, b)
		_ = r.AppendHistory(ctx, entry(t, a.ID, base, cases.KindReceived))
		got, err := r.ListHistory(ctx, b.ID)
		if err != nil || len(got) != 0 {
			t.Fatalf("got %v, %v", got, err)
		}
		if got, _ := r.ListHistory(ctx, a.ID); len(got) != 1 {
			t.Fatalf("a has %d entries", len(got))
		}
	})

	run("history many entries", func(t *testing.T, r cases.Repository) {
		c := newCase(t)
		_ = r.Create(ctx, c)
		const n = 30
		for i := 0; i < n; i++ {
			e := entry(t, c.ID, base.Add(time.Duration(i)*time.Millisecond), cases.KindStatusChanged)
			if err := r.AppendHistory(ctx, e); err != nil {
				t.Fatal(err)
			}
		}
		got, err := r.ListHistory(ctx, c.ID)
		if err != nil || len(got) != n {
			t.Fatalf("got %d, %v", len(got), err)
		}
		for i := 1; i < len(got); i++ {
			if got[i-1].ID >= got[i].ID {
				t.Fatal("not ordered")
			}
		}
	})

	run("history invalid entry", func(t *testing.T, r cases.Repository) {
		c := newCase(t)
		e := entry(t, c.ID, base, cases.KindReceived)
		e.Actor = "nobody"
		if err := r.AppendHistory(ctx, e); err == nil {
			t.Fatal("want validation error")
		}
	})

	run("list newest first, filtered by status, limited", func(t *testing.T, r cases.Repository) {
		// ids[0] is the newest by creation time, ids[2] the oldest.
		var ids []string
		for i := 0; i < 3; i++ {
			c := newCaseAt(t, base.Add(-time.Duration(i)*time.Second))
			if err := r.Create(ctx, c); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, c.ID)
		}
		// status changes move cases between statuses but not their creation order
		if _, err := r.Classify(ctx, ids[0], 1, "billing", base.Add(2*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if _, err := r.UpdateStatus(ctx, ids[1], 1, cases.StatusHumanQueue, base.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		all, err := r.List(ctx, nil, 10)
		if err != nil || len(all) != 3 {
			t.Fatalf("all = %d, %v", len(all), err)
		}
		if all[0].ID != ids[0] || all[1].ID != ids[1] || all[2].ID != ids[2] {
			t.Fatalf("order = %s %s %s, want %v", all[0].ID, all[1].ID, all[2].ID, ids)
		}
		if all[0].Category != "billing" || all[0].Subject == "" {
			t.Fatalf("case not fully loaded: %+v", all[0])
		}
		st := cases.StatusHumanQueue
		hq, err := r.List(ctx, &st, 10)
		if err != nil || len(hq) != 1 || hq[0].ID != ids[1] {
			t.Fatalf("human_queue = %v, %v", hq, err)
		}
		two, err := r.List(ctx, nil, 2)
		if err != nil || len(two) != 2 || two[0].ID != ids[0] {
			t.Fatalf("limit = %v, %v", two, err)
		}
	})

	run("list by status follows status changes and merges all newest first", func(t *testing.T, r cases.Repository) {
		const n = 12
		ids := make([]string, n)
		for i := 0; i < n; i++ {
			c := newCaseAt(t, base.Add(-time.Duration(i)*time.Second)) // ids[0] newest
			if err := r.Create(ctx, c); err != nil {
				t.Fatal(err)
			}
			ids[i] = c.ID
		}
		for _, i := range []int{1, 4, 7} {
			if _, err := r.Classify(ctx, ids[i], 1, "billing", base); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := r.UpdateStatus(ctx, ids[4], 2, cases.StatusRouted, base); err != nil {
			t.Fatal(err)
		}
		check := func(name string, st *cases.Status, limit int, want ...int) {
			got, err := r.List(ctx, st, limit)
			if err != nil || len(got) != len(want) {
				t.Fatalf("%s: got %d, %v, want %d", name, len(got), err, len(want))
			}
			for k, w := range want {
				if got[k].ID != ids[w] {
					t.Fatalf("%s: position %d = %s, want ids[%d]", name, k, got[k].ID, w)
				}
			}
		}
		recv, cls, rt := cases.StatusReceived, cases.StatusClassified, cases.StatusRouted
		check("classified", &cls, 10, 1, 7)
		check("routed", &rt, 10, 4)
		check("received limited", &recv, 3, 0, 2, 3)
		check("all limited", nil, 5, 0, 1, 2, 3, 4)
		got, err := r.List(ctx, nil, 100)
		if err != nil || len(got) != n {
			t.Fatalf("all = %d, %v", len(got), err)
		}
		if got, err := r.List(ctx, nil, 0); err != nil || len(got) != 0 {
			t.Fatalf("limit 0 = %d, %v", len(got), err)
		}
	})

	run("list ignores history and is empty when no cases", func(t *testing.T, r cases.Repository) {
		got, err := r.List(ctx, nil, 10)
		if err != nil || len(got) != 0 {
			t.Fatalf("empty = %v, %v", got, err)
		}
		c := newCase(t)
		if err := r.Create(ctx, c); err != nil {
			t.Fatal(err)
		}
		if err := r.AppendHistory(ctx, entry(t, c.ID, base, cases.KindReceived)); err != nil {
			t.Fatal(err)
		}
		got, err = r.List(ctx, nil, 10)
		if err != nil || len(got) != 1 {
			t.Fatalf("got %d, %v", len(got), err)
		}
	})
}
