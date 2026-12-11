package memory

import (
	"context"
	"sort"
	"time"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/bus"
)

var _ bus.Outbox = (*Repo)(nil)

// PutOutbox implements bus.Outbox (an existing item is kept).
func (r *Repo) PutOutbox(_ context.Context, p bus.Pending, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.outbox == nil {
		r.outbox = map[string]map[string]bus.Pending{}
	}
	m := r.outbox[p.CaseID]
	if m == nil {
		m = map[string]bus.Pending{}
		r.outbox[p.CaseID] = m
	}
	if _, ok := m[p.DetailType]; !ok {
		if p.StagedAt.IsZero() {
			p.StagedAt = time.Now()
		}
		m[p.DetailType] = p
	}
	return nil
}

// ListOutbox implements bus.Outbox.
func (r *Repo) ListOutbox(_ context.Context, caseID string) ([]bus.Pending, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]bus.Pending, 0, len(r.outbox[caseID]))
	for _, p := range r.outbox[caseID] {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DetailType < out[j].DetailType })
	return out, nil
}

// DeleteOutbox implements bus.Outbox.
func (r *Repo) DeleteOutbox(_ context.Context, caseID, detailType string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.outbox[caseID], detailType)
	return nil
}

// ListStaleOutbox implements bus.Outbox.
func (r *Repo) ListStaleOutbox(_ context.Context, olderThan time.Time, limit int) ([]bus.Pending, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []bus.Pending
	for _, m := range r.outbox {
		for _, p := range m {
			if p.StagedAt.Before(olderThan) {
				out = append(out, p)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].StagedAt.Equal(out[j].StagedAt) {
			return out[i].StagedAt.Before(out[j].StagedAt)
		}
		return out[i].CaseID+out[i].DetailType < out[j].CaseID+out[j].DetailType
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
