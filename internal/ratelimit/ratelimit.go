// Package ratelimit defines a fixed-window rate limiter port and an
// in-memory implementation for tests and local use.
package ratelimit

import (
	"context"
	"sync"
	"time"
)

// Limiter counts hits per key in fixed windows.
type Limiter interface {
	// Allow records one hit for key. It returns false (and how long until
	// the window ends) when the key is over its limit; denied hits are not
	// counted. A non-nil error means the store failed and the caller decides.
	Allow(ctx context.Context, key string) (allowed bool, retryAfter time.Duration, err error)
}

// Memory is a mutex-guarded in-memory Limiter.
type Memory struct {
	Limit  int
	Window time.Duration
	Now    func() time.Time // default time.Now

	mu      sync.Mutex
	windows map[string]entry
}

type entry struct {
	start time.Time
	count int
}

var _ Limiter = (*Memory)(nil)

// Allow implements Limiter.
func (m *Memory) Allow(_ context.Context, key string) (bool, time.Duration, error) {
	now := time.Now
	if m.Now != nil {
		now = m.Now
	}
	t := now()
	start := t.Truncate(m.Window)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.windows == nil {
		m.windows = map[string]entry{}
	}
	e := m.windows[key]
	if !e.start.Equal(start) {
		e = entry{start: start}
	}
	if e.count >= m.Limit {
		m.windows[key] = e
		return false, start.Add(m.Window).Sub(t), nil
	}
	e.count++
	m.windows[key] = e
	return true, 0, nil
}

// Prefixed namespaces every key of Next with Prefix, so two limits that share
// one store (one DynamoDB table) never share a counter.
type Prefixed struct {
	Next   Limiter
	Prefix string
}

var _ Limiter = Prefixed{}

// Allow implements Limiter.
func (p Prefixed) Allow(ctx context.Context, key string) (bool, time.Duration, error) {
	return p.Next.Allow(ctx, p.Prefix+key)
}
