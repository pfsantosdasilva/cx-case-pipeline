package rules

import (
	"testing"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/classify"
)

func TestDecide(t *testing.T) {
	const (
		bill = classify.CategoryBilling
		ord  = classify.CategoryOrder
		tech = classify.CategoryTechnical
		acc  = classify.CategoryAccount
		out  = classify.CategoryOutage
		oth  = classify.CategoryOther
		low  = classify.UrgencyLow
		med  = classify.UrgencyMedium
		high = classify.UrgencyHigh
	)
	tests := []struct {
		name     string
		in       classify.Result
		rule     string
		action   Action
		team     string
		template string
		status   cases.Status
	}{
		{"low confidence", classify.Result{Category: bill, Urgency: med, Confidence: 0.5}, "low_confidence", ActionHuman, "", "", cases.StatusHumanQueue},
		{"just below 0.70", classify.Result{Category: tech, Urgency: med, Confidence: 0.699}, "low_confidence", ActionHuman, "", "", cases.StatusHumanQueue},
		{"exactly 0.70 passes", classify.Result{Category: tech, Urgency: med, Confidence: 0.70}, "technical", ActionRoute, "support-l2", "", cases.StatusRouted},
		{"outage", classify.Result{Category: out, Urgency: med, Confidence: 0.9}, "outage", ActionRoute, "sre", "", cases.StatusRouted},
		{"outage high urgency still routes", classify.Result{Category: out, Urgency: high, Confidence: 0.9}, "outage", ActionRoute, "sre", "", cases.StatusRouted},
		{"outage low confidence goes to human", classify.Result{Category: out, Urgency: high, Confidence: 0.6}, "low_confidence", ActionHuman, "", "", cases.StatusHumanQueue},
		{"high urgency", classify.Result{Category: tech, Urgency: high, Confidence: 0.9}, "high_urgency", ActionHuman, "", "", cases.StatusHumanQueue},
		{"billing high urgency goes to human", classify.Result{Category: bill, Urgency: high, Confidence: 0.95}, "high_urgency", ActionHuman, "", "", cases.StatusHumanQueue},
		{"billing auto reply", classify.Result{Category: bill, Urgency: med, Confidence: 0.9}, "known_billing", ActionAutoReply, "", "billing_faq", cases.StatusAutoReplied},
		{"billing exactly 0.85", classify.Result{Category: bill, Urgency: low, Confidence: 0.85}, "known_billing", ActionAutoReply, "", "billing_faq", cases.StatusAutoReplied},
		{"billing just below 0.85 falls to default", classify.Result{Category: bill, Urgency: low, Confidence: 0.849}, "default", ActionHuman, "", "", cases.StatusHumanQueue},
		{"order with id", classify.Result{Category: ord, Urgency: med, Confidence: 0.8, OrderID: "ORD-1"}, "order_with_id", ActionRoute, "fulfillment", "", cases.StatusRouted},
		{"order without id", classify.Result{Category: ord, Urgency: med, Confidence: 0.8}, "default", ActionHuman, "", "", cases.StatusHumanQueue},
		{"technical", classify.Result{Category: tech, Urgency: low, Confidence: 0.8}, "technical", ActionRoute, "support-l2", "", cases.StatusRouted},
		{"account", classify.Result{Category: acc, Urgency: med, Confidence: 0.8}, "account", ActionRoute, "accounts", "", cases.StatusRouted},
		{"other", classify.Result{Category: oth, Urgency: low, Confidence: 0.9}, "default", ActionHuman, "", "", cases.StatusHumanQueue},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := Decide(tc.in)
			if d.Rule != tc.rule || d.Action != tc.action || d.Team != tc.team || d.Template != tc.template {
				t.Fatalf("Decide() = %+v, want rule=%s action=%s team=%q template=%q", d, tc.rule, tc.action, tc.team, tc.template)
			}
			if d.Reason == "" {
				t.Fatal("empty reason")
			}
			if got := d.Status(); got != tc.status {
				t.Fatalf("Status() = %s, want %s", got, tc.status)
			}
			if !cases.CanTransition(cases.StatusClassified, d.Status()) {
				t.Fatalf("classified -> %s is not a valid transition", d.Status())
			}
		})
	}
}
