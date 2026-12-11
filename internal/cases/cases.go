// Package cases is the case domain: the Case model, its status machine,
// history entries and the Repository port. It has no AWS imports.
package cases

import (
	"errors"
	"fmt"
	"io"
	"net/mail"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Source is where a case came from.
type Source string

// Case sources.
const (
	SourceForm    Source = "form"
	SourceWebhook Source = "webhook"
	SourceEvent   Source = "event"
)

// Valid reports whether s is a known source.
func (s Source) Valid() bool {
	return s == SourceForm || s == SourceWebhook || s == SourceEvent
}

// Field limits.
const (
	MaxSubjectLen     = 200
	MaxBodyRunes      = 5000
	MaxEmailLen       = 254
	MaxExternalRefLen = 200
	// TTL is how long a case (and its history) is kept.
	TTL = 24 * time.Hour
)

// Case is a customer-experience case moving through the pipeline.
type Case struct {
	ID            string
	Source        Source
	Subject       string
	Body          string
	CustomerEmail string // optional
	ExternalRef   string // optional upstream ticket/event id
	Status        Status
	Category      string // empty until classified
	CreatedAt     time.Time
	UpdatedAt     time.Time
	Version       int // optimistic locking, starts at 1
	ExpiresAt     time.Time
}

// NewInput holds the caller-supplied fields of a new case.
type NewInput struct {
	ID            string // optional; random time-sortable ID when empty
	Source        Source
	Subject       string
	Body          string
	CustomerEmail string
	ExternalRef   string
}

// Clock returns the current time.
type Clock func() time.Time

// New validates in and builds a Case in status received. now and rnd are
// injected for tests (use time.Now and crypto/rand.Reader in production).
func New(in NewInput, now Clock, rnd io.Reader) (Case, error) {
	t := now().UTC().Truncate(time.Millisecond)
	id := in.ID
	if id == "" {
		var err error
		if id, err = NewID(t, rnd); err != nil {
			return Case{}, err
		}
	}
	c := Case{
		ID:            id,
		Source:        in.Source,
		Subject:       strings.TrimSpace(in.Subject),
		Body:          strings.TrimSpace(in.Body),
		CustomerEmail: strings.TrimSpace(in.CustomerEmail),
		ExternalRef:   strings.TrimSpace(in.ExternalRef),
		Status:        StatusReceived,
		CreatedAt:     t,
		UpdatedAt:     t,
		Version:       1,
		ExpiresAt:     t.Add(TTL),
	}
	if err := c.Validate(); err != nil {
		return Case{}, err
	}
	return c, nil
}

// Validate checks every field and returns all problems joined.
func (c Case) Validate() error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	if !validID(c.ID) {
		add("id %q is invalid", c.ID)
	}
	if !c.Source.Valid() {
		add("source %q is invalid", c.Source)
	}
	if c.Subject == "" || utf8.RuneCountInString(c.Subject) > MaxSubjectLen {
		add("subject is required and at most %d characters", MaxSubjectLen)
	}
	if c.Body == "" || utf8.RuneCountInString(c.Body) > MaxBodyRunes {
		add("body is required and at most %d characters", MaxBodyRunes)
	}
	if c.CustomerEmail != "" {
		a, err := mail.ParseAddress(c.CustomerEmail)
		if err != nil || a.Address != c.CustomerEmail || len(c.CustomerEmail) > MaxEmailLen {
			add("customer email is invalid")
		}
	}
	if utf8.RuneCountInString(c.ExternalRef) > MaxExternalRefLen {
		add("external ref is at most %d characters", MaxExternalRefLen)
	}
	if !c.Status.Valid() {
		add("status %q is invalid", c.Status)
	}
	if c.Version < 1 {
		add("version must be >= 1")
	}
	return errors.Join(errs...)
}

// SortNewestFirst orders cs by CreatedAt descending, then ID descending.
func SortNewestFirst(cs []Case) {
	sort.Slice(cs, func(i, j int) bool {
		if !cs[i].CreatedAt.Equal(cs[j].CreatedAt) {
			return cs[i].CreatedAt.After(cs[j].CreatedAt)
		}
		return cs[i].ID > cs[j].ID
	})
}
