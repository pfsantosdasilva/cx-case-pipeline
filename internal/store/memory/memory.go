// Package memory is an in-memory cases.Repository for unit tests.
package memory

import (
	"context"
	"maps"
	"sort"
	"sync"
	"time"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/bus"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
)

// Repo is a mutex-guarded in-memory repository.
type Repo struct {
	mu      sync.Mutex
	cases   map[string]cases.Case
	history map[string]map[string]cases.HistoryEntry // caseID -> entryID -> entry
	outbox  map[string]map[string]bus.Pending        // caseID -> detail type -> pending event
}

var _ cases.Repository = (*Repo)(nil)

// New returns an empty repository.
func New() *Repo {
	return &Repo{cases: map[string]cases.Case{}, history: map[string]map[string]cases.HistoryEntry{}}
}

// Create implements cases.Repository.
func (r *Repo) Create(_ context.Context, c cases.Case) error {
	if err := c.Validate(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.cases[c.ID]; ok {
		return cases.ErrAlreadyExists
	}
	r.cases[c.ID] = c
	return nil
}

// Get implements cases.Repository.
func (r *Repo) Get(_ context.Context, id string) (cases.Case, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.cases[id]
	if !ok {
		return cases.Case{}, cases.ErrNotFound
	}
	return c, nil
}

// UpdateStatus implements cases.Repository.
func (r *Repo) UpdateStatus(_ context.Context, id string, expectedVersion int, to cases.Status, at time.Time) (cases.Case, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.cases[id]
	if !ok {
		return cases.Case{}, cases.ErrNotFound
	}
	if c.Version != expectedVersion {
		return cases.Case{}, cases.ErrConflict
	}
	if !cases.CanTransition(c.Status, to) {
		return cases.Case{}, cases.ErrInvalidTransition
	}
	c.Status = to
	c.UpdatedAt = at.UTC()
	c.Version++
	r.cases[id] = c
	return c, nil
}

// Classify implements cases.Repository.
func (r *Repo) Classify(_ context.Context, id string, expectedVersion int, category string, at time.Time) (cases.Case, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.cases[id]
	if !ok {
		return cases.Case{}, cases.ErrNotFound
	}
	if c.Version != expectedVersion {
		return cases.Case{}, cases.ErrConflict
	}
	if !cases.CanTransition(c.Status, cases.StatusClassified) {
		return cases.Case{}, cases.ErrInvalidTransition
	}
	c.Status = cases.StatusClassified
	c.Category = category
	c.UpdatedAt = at.UTC()
	c.Version++
	r.cases[id] = c
	return c, nil
}

// AppendHistory implements cases.Repository.
func (r *Repo) AppendHistory(_ context.Context, e cases.HistoryEntry) error {
	if err := e.Validate(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.history[e.CaseID]
	if m == nil {
		m = map[string]cases.HistoryEntry{}
		r.history[e.CaseID] = m
	}
	if _, ok := m[e.ID]; ok {
		return cases.ErrAlreadyExists
	}
	e.Data = maps.Clone(e.Data)
	m[e.ID] = e
	return nil
}

// ListHistory implements cases.Repository.
func (r *Repo) ListHistory(_ context.Context, caseID string) ([]cases.HistoryEntry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]cases.HistoryEntry, 0, len(r.history[caseID]))
	for _, e := range r.history[caseID] {
		e.Data = maps.Clone(e.Data)
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// List implements cases.Repository.
func (r *Repo) List(_ context.Context, status *cases.Status, limit int) ([]cases.Case, error) {
	r.mu.Lock()
	out := make([]cases.Case, 0, len(r.cases))
	for _, c := range r.cases {
		if status == nil || c.Status == *status {
			out = append(out, c)
		}
	}
	r.mu.Unlock()
	cases.SortNewestFirst(out)
	if limit >= 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
