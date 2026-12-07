// Package rules holds the deterministic business rules that decide what happens
// to a case after AI classification. The model never decides the action.
// Everything here is a pure function.
package rules

import (
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/classify"
)

// Version identifies the rule set; it is recorded in the case history.
const Version = "2026-12-07"

// Confidence thresholds.
const (
	// MinConfidence is the floor below which a human decides.
	MinConfidence = 0.70
	// AutoReplyConfidence is the minimum confidence for an automatic reply.
	AutoReplyConfidence = 0.85
)

// Action is what the pipeline does with a classified case.
type Action string

// Actions.
const (
	ActionAutoReply Action = "auto_reply"
	ActionRoute     Action = "route"
	ActionHuman     Action = "human"
)

// Decision is the outcome of Decide.
type Decision struct {
	Action   Action
	Rule     string // name of the rule that matched
	Team     string // for route
	Template string // for auto_reply
	Reason   string
}

// Status is the case status that follows the decision.
func (d Decision) Status() cases.Status {
	switch d.Action {
	case ActionAutoReply:
		return cases.StatusAutoReplied
	case ActionRoute:
		return cases.StatusRouted
	default:
		return cases.StatusHumanQueue
	}
}

// Decide applies the ordered rules to a classification; the first match wins.
func Decide(r classify.Result) Decision {
	switch {
	case r.Confidence < MinConfidence:
		return Decision{Action: ActionHuman, Rule: "low_confidence", Reason: "confidence below threshold"}
	case r.Category == classify.CategoryOutage:
		return Decision{Action: ActionRoute, Rule: "outage", Team: "sre", Reason: "outage reports go to SRE"}
	case r.Urgency == classify.UrgencyHigh:
		return Decision{Action: ActionHuman, Rule: "high_urgency", Reason: "high urgency needs a person"}
	case r.Category == classify.CategoryBilling && r.Confidence >= AutoReplyConfidence:
		return Decision{Action: ActionAutoReply, Rule: "known_billing", Template: "billing_faq", Reason: "confident billing question"}
	case r.Category == classify.CategoryOrder && r.OrderID != "":
		return Decision{Action: ActionRoute, Rule: "order_with_id", Team: "fulfillment", Reason: "order question with an order id"}
	case r.Category == classify.CategoryTechnical:
		return Decision{Action: ActionRoute, Rule: "technical", Team: "support-l2", Reason: "technical issue"}
	case r.Category == classify.CategoryAccount:
		return Decision{Action: ActionRoute, Rule: "account", Team: "accounts", Reason: "account issue"}
	default:
		return Decision{Action: ActionHuman, Rule: "default", Reason: "no rule matched"}
	}
}
