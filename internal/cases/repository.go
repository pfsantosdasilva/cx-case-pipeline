package cases

import (
	"context"
	"errors"
	"time"
)

// Repository errors.
var (
	ErrNotFound          = errors.New("cases: not found")
	ErrAlreadyExists     = errors.New("cases: already exists")
	ErrConflict          = errors.New("cases: version conflict")
	ErrInvalidTransition = errors.New("cases: invalid status transition")
)

// Repository stores cases and their append-only history.
type Repository interface {
	// Create stores a new case; ErrAlreadyExists if the ID is taken.
	Create(ctx context.Context, c Case) error
	// Get returns a case; ErrNotFound if missing.
	Get(ctx context.Context, id string) (Case, error)
	// UpdateStatus moves a case to a new status if its Version equals
	// expectedVersion. It returns ErrNotFound, ErrConflict (stale version) or
	// ErrInvalidTransition, and bumps Version and UpdatedAt on success.
	UpdateStatus(ctx context.Context, id string, expectedVersion int, to Status, at time.Time) (Case, error)
	// Classify moves a received case to classified and stores its category,
	// with the same version and transition checks as UpdateStatus.
	Classify(ctx context.Context, id string, expectedVersion int, category string, at time.Time) (Case, error)
	// List returns cases (optionally only those in status), newest UpdatedAt
	// first, at most limit of them.
	List(ctx context.Context, status *Status, limit int) ([]Case, error)
	// AppendHistory adds an entry; ErrAlreadyExists if its ID is taken.
	AppendHistory(ctx context.Context, e HistoryEntry) error
	// ListHistory returns all entries of a case, oldest first.
	ListHistory(ctx context.Context, caseID string) ([]HistoryEntry, error)
}
