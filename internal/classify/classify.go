// Package classify defines the case classifier port and the validation
// guardrail applied to model output. It has no AWS imports.
package classify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strings"

	"github.com/pfsantosdasilva/cx-case-pipeline/internal/cases"
)

// MaxOutputBytes caps the size of model output accepted by ParseResult.
const MaxOutputBytes = 4 << 10

// ErrInvalidOutput wraps every error caused by unusable classifier output.
var ErrInvalidOutput = errors.New("invalid classifier output")

// ErrQuotaExceeded means a daily LLM call quota is used up. The case needs a human.
var ErrQuotaExceeded = errors.New("classifier quota exceeded")

// ErrUnavailable means the classifier failed in a way retrying will not fix
// (bad credentials, unknown model, rejected request). The case needs a human.
var ErrUnavailable = errors.New("classifier unavailable")

// Category is the closed set of case categories.
type Category string

// Categories.
const (
	CategoryBilling   Category = "billing"
	CategoryOrder     Category = "order"
	CategoryTechnical Category = "technical"
	CategoryAccount   Category = "account"
	CategoryOutage    Category = "outage"
	CategoryOther     Category = "other"
)

// Urgency is the case urgency level.
type Urgency string

// Urgency levels.
const (
	UrgencyLow    Urgency = "low"
	UrgencyMedium Urgency = "medium"
	UrgencyHigh   Urgency = "high"
)

// Input is what the classifier sees about a case.
type Input struct {
	CaseID  string
	Subject string
	Body    string
	Source  cases.Source
}

// Result is the structured classification of a case.
type Result struct {
	Category   Category `json:"category"`
	AccountID  string   `json:"account_id,omitempty"`
	OrderID    string   `json:"order_id,omitempty"`
	Urgency    Urgency  `json:"urgency"`
	Confidence float64  `json:"confidence"`
}

// Classifier classifies a case. Implementations must treat Input as untrusted
// and return only validated Results.
type Classifier interface {
	Classify(ctx context.Context, in Input) (Result, error)
}

var idPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// ParseModelText is ParseResult for raw model text: it tolerates surrounding
// whitespace and a single ```json fence, nothing else.
func ParseModelText(text string) (Result, error) {
	t := strings.TrimSpace(text)
	if strings.HasPrefix(t, "```") && strings.HasSuffix(t, "```") && len(t) >= 6 {
		t = strings.TrimSuffix(strings.TrimPrefix(t, "```"), "```")
		t = strings.TrimSpace(strings.TrimPrefix(t, "json"))
	}
	return ParseResult([]byte(t))
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidOutput, fmt.Sprintf(format, args...))
}

// Validate checks that r only holds known enum values, a confidence in
// [0,1] and conservative IDs.
func (r Result) Validate() error {
	switch r.Category {
	case CategoryBilling, CategoryOrder, CategoryTechnical, CategoryAccount, CategoryOutage, CategoryOther:
	default:
		return invalid("unknown category (%d bytes)", len(r.Category))
	}
	switch r.Urgency {
	case UrgencyLow, UrgencyMedium, UrgencyHigh:
	default:
		return invalid("unknown urgency (%d bytes)", len(r.Urgency))
	}
	if math.IsNaN(r.Confidence) || r.Confidence < 0 || r.Confidence > 1 {
		return invalid("confidence out of range")
	}
	if r.AccountID != "" && !idPattern.MatchString(r.AccountID) {
		return invalid("bad account_id")
	}
	if r.OrderID != "" && !idPattern.MatchString(r.OrderID) {
		return invalid("bad order_id")
	}
	return nil
}

// ParseResult strictly decodes model output: size-capped, no unknown fields,
// no trailing data, then Validate. All failures wrap ErrInvalidOutput.
func ParseResult(data []byte) (Result, error) {
	if len(data) > MaxOutputBytes {
		return Result{}, invalid("output larger than %d bytes", MaxOutputBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var r Result
	if err := dec.Decode(&r); err != nil {
		return Result{}, invalid("decode: %v", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Result{}, invalid("trailing data after JSON object")
	}
	if err := r.Validate(); err != nil {
		return Result{}, err
	}
	return r, nil
}
