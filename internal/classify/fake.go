package classify

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

var (
	accountRe = regexp.MustCompile(`ACC-\d{1,20}`)
	orderRe   = regexp.MustCompile(`ORD-\d{1,20}`)
)

type rule struct {
	category   Category
	urgency    Urgency
	confidence float64
	keywords   []string
}

// Rules are checked in order; the first match wins.
var fakeRules = []rule{
	{CategoryOutage, UrgencyHigh, 0.9, []string{"outage", "is down", "are down", "went down"}},
	{CategoryBilling, UrgencyMedium, 0.85, []string{"refund", "invoice", "charge", "billing"}},
	{CategoryOrder, UrgencyMedium, 0.85, []string{"order", "delivery", "shipping", "package"}},
	{CategoryAccount, UrgencyMedium, 0.8, []string{"password", "login", "account"}},
	{CategoryTechnical, UrgencyMedium, 0.8, []string{"error", "bug", "crash", "not working"}},
}

// ToolCaller runs a read-only tool (see the tools package). Errors from Call
// are tool errors (not found, bad input): the caller treats them as "no data".
type ToolCaller interface {
	Call(ctx context.Context, name string, input json.RawMessage) (json.RawMessage, error)
}

// Fake is a deterministic keyword-based Classifier for local runs and tests.
// Its output goes through ParseResult, like a real model's would. With Tools
// set it behaves like a tool-using model: IDs found in the text are looked up,
// and only IDs the tools confirm are put in the Result. Without Tools it
// copies IDs from the text as they are.
type Fake struct {
	Tools ToolCaller
}

var _ Classifier = Fake{}

// Classify implements Classifier.
func (f Fake) Classify(ctx context.Context, in Input) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	text := in.Subject + "\n" + in.Body
	lower := strings.ToLower(text)

	res := Result{Category: CategoryOther, Urgency: UrgencyLow, Confidence: 0.3}
	for _, r := range fakeRules {
		if containsAny(lower, r.keywords) {
			res.Category, res.Urgency, res.Confidence = r.category, r.urgency, r.confidence
			break
		}
	}
	res.AccountID = accountRe.FindString(text)
	res.OrderID = orderRe.FindString(text)
	if f.Tools != nil {
		f.useTools(ctx, lower, &res)
	}

	raw, err := json.Marshal(res)
	if err != nil {
		return Result{}, fmt.Errorf("marshal fake output: %w", err)
	}
	return ParseResult(raw)
}

func containsAny(s string, words []string) bool {
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

// useTools looks up the IDs and services mentioned in the text and adjusts res.
func (f Fake) useTools(ctx context.Context, lower string, res *Result) {
	if res.AccountID != "" {
		var a struct {
			Status string `json:"status"`
		}
		if !f.lookup(ctx, "get_account", map[string]string{"account_id": res.AccountID}, &a) {
			res.AccountID = ""
		}
	}
	if res.OrderID != "" {
		var o struct {
			Status string `json:"status"`
		}
		if !f.lookup(ctx, "get_order", map[string]string{"order_id": res.OrderID}, &o) {
			res.OrderID = ""
		} else if (o.Status == "delayed" || o.Status == "lost") && res.Category != CategoryOutage {
			res.Category, res.Urgency, res.Confidence = CategoryOrder, UrgencyHigh, 0.9
		}
	}
	if res.Category == CategoryOutage {
		var inc struct {
			Incidents []struct {
				Service string `json:"service"`
			} `json:"incidents"`
		}
		if f.lookup(ctx, "recent_incidents", map[string]string{}, &inc) {
			for _, i := range inc.Incidents {
				if strings.Contains(lower, strings.ToLower(i.Service)) {
					res.Confidence = 0.95
					break
				}
			}
		}
	}
}

// lookup calls a tool and decodes its result into out; false means no data.
func (f Fake) lookup(ctx context.Context, name string, args map[string]string, out any) bool {
	in, err := json.Marshal(args)
	if err != nil {
		return false
	}
	raw, err := f.Tools.Call(ctx, name, in)
	if err != nil {
		return false
	}
	return json.Unmarshal(raw, out) == nil
}
