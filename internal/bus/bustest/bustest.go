// Package bustest has a fake bus.Publisher for tests.
package bustest

import (
	"context"
	"errors"
	"sync"
)

// Event is one published event.
type Event struct {
	DetailType string
	Detail     []byte
}

// Publisher records events and can be told to fail.
type Publisher struct {
	mu     sync.Mutex
	Fail   bool
	Events []Event
}

// Publish implements bus.Publisher.
func (p *Publisher) Publish(_ context.Context, detailType string, detail []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.Fail {
		return errors.New("bus unavailable")
	}
	p.Events = append(p.Events, Event{DetailType: detailType, Detail: detail})
	return nil
}

// SetFail switches failures on or off.
func (p *Publisher) SetFail(v bool) {
	p.mu.Lock()
	p.Fail = v
	p.mu.Unlock()
}

// Count returns how many events of detailType were published.
func (p *Publisher) Count(detailType string) (n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range p.Events {
		if e.DetailType == detailType {
			n++
		}
	}
	return n
}
