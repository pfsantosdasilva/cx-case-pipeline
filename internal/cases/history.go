package cases

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// History kinds.
const (
	KindReceived      = "received"
	KindClassified    = "classified"
	KindRuleApplied   = "rule_applied"
	KindStatusChanged = "status_changed"
	KindResolved      = "resolved"
)

// Actors; agents are written "agent:<name>".
const (
	ActorSystem = "system"
	ActorAI     = "ai"
	ActorRules  = "rules"
)

// History data caps.
const (
	MaxDataKeys  = 20
	MaxDataBytes = 10000
)

var kindRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

// HistoryEntry is one append-only event in a case timeline. IDs are created
// with NewID and sort in creation order.
type HistoryEntry struct {
	CaseID string
	ID     string
	At     time.Time
	Kind   string
	Actor  string
	Data   map[string]string
}

// Validate checks the entry fields and the Data size cap.
func (e HistoryEntry) Validate() error {
	var errs []error
	if !validID(e.CaseID) {
		errs = append(errs, fmt.Errorf("case id %q is invalid", e.CaseID))
	}
	if !validID(e.ID) {
		errs = append(errs, fmt.Errorf("entry id %q is invalid", e.ID))
	}
	if e.At.IsZero() {
		errs = append(errs, errors.New("at is required"))
	}
	if !kindRe.MatchString(e.Kind) {
		errs = append(errs, fmt.Errorf("kind %q is invalid", e.Kind))
	}
	if !validActor(e.Actor) {
		errs = append(errs, fmt.Errorf("actor %q is invalid", e.Actor))
	}
	if len(e.Data) > MaxDataKeys {
		errs = append(errs, fmt.Errorf("data has more than %d keys", MaxDataKeys))
	}
	size := 0
	for k, v := range e.Data {
		size += len(k) + len(v)
	}
	if size > MaxDataBytes {
		errs = append(errs, fmt.Errorf("data is larger than %d bytes", MaxDataBytes))
	}
	return errors.Join(errs...)
}

func validActor(a string) bool {
	switch a {
	case ActorSystem, ActorAI, ActorRules:
		return true
	}
	name, ok := strings.CutPrefix(a, "agent:")
	return ok && name != "" && len(name) <= 64
}
