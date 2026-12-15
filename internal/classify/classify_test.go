package classify

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/pfsantosdasilva/cx-case-pipeline/internal/cases"
	"github.com/pfsantosdasilva/cx-case-pipeline/internal/classify/tools"
)

func TestFake(t *testing.T) {
	tests := []struct {
		name, subject, body string
		want                Result
	}{
		{"billing", "Refund please", "I was charged twice", Result{Category: CategoryBilling, Urgency: UrgencyMedium, Confidence: 0.85}},
		{"order", "Where is it", "my delivery is late", Result{Category: CategoryOrder, Urgency: UrgencyMedium, Confidence: 0.85}},
		{"outage", "Help", "The service is DOWN for everyone", Result{Category: CategoryOutage, Urgency: UrgencyHigh, Confidence: 0.9}},
		{"account", "Login", "cannot reset my password", Result{Category: CategoryAccount, Urgency: UrgencyMedium, Confidence: 0.8}},
		{"technical", "Crash", "the app shows an error", Result{Category: CategoryTechnical, Urgency: UrgencyMedium, Confidence: 0.8}},
		{"other", "Hello", "just saying hi", Result{Category: CategoryOther, Urgency: UrgencyLow, Confidence: 0.3}},
		{"ids", "Invoice", "ACC-123 and ORD-456 are affected", Result{Category: CategoryBilling, AccountID: "ACC-123", OrderID: "ORD-456", Urgency: UrgencyMedium, Confidence: 0.85}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := Input{CaseID: "c1", Subject: tt.subject, Body: tt.body, Source: cases.SourceForm}
			got, err := Fake{}.Classify(context.Background(), in)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("got %+v want %+v", got, tt.want)
			}
			again, _ := Fake{}.Classify(context.Background(), in)
			if again != got {
				t.Fatalf("not deterministic: %+v vs %+v", got, again)
			}
		})
	}
}

func TestFakeCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (Fake{}).Classify(ctx, Input{Subject: "refund"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestParseResult(t *testing.T) {
	ok := `{"category":"billing","account_id":"ACC-1","urgency":"low","confidence":0.5}`
	if r, err := ParseResult([]byte(ok)); err != nil || r.Category != CategoryBilling || r.AccountID != "ACC-1" {
		t.Fatalf("valid output rejected: %+v %v", r, err)
	}
	tests := []struct{ name, in string }{
		{"unknown field", `{"category":"other","urgency":"low","confidence":0.5,"extra":1}`},
		{"bad category", `{"category":"spam","urgency":"low","confidence":0.5}`},
		{"bad urgency", `{"category":"other","urgency":"urgent","confidence":0.5}`},
		{"confidence high", `{"category":"other","urgency":"low","confidence":1.5}`},
		{"confidence negative", `{"category":"other","urgency":"low","confidence":-0.1}`},
		{"oversized", `{"category":"other","urgency":"low","confidence":0.5,"account_id":"` + strings.Repeat("a", MaxOutputBytes) + `"}`},
		{"trailing data", ok + ` {"x":1}`},
		{"trailing garbage", ok + `xyz`},
		{"bad account id", `{"category":"other","account_id":"a b;drop","urgency":"low","confidence":0.5}`},
		{"long order id", `{"category":"other","order_id":"` + strings.Repeat("1", 65) + `","urgency":"low","confidence":0.5}`},
		{"malformed", `{"category":`},
		{"empty", ``},
		{"wrong type", `{"category":"other","urgency":"low","confidence":"high"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := ParseResult([]byte(tt.in)); !errors.Is(err, ErrInvalidOutput) {
				t.Fatalf("got %v, want ErrInvalidOutput", err)
			}
		})
	}
}

func TestValidateNaN(t *testing.T) {
	r := Result{Category: CategoryOther, Urgency: UrgencyLow, Confidence: math.NaN()}
	if err := r.Validate(); !errors.Is(err, ErrInvalidOutput) {
		t.Fatalf("got %v", err)
	}
}

func TestFakeWithTools(t *testing.T) {
	reg, err := tools.NewRegistry(time.Now)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, subject, body string
		want                Result
	}{
		{"known order", "Where is it", "order ORD-5002 please", Result{Category: CategoryOrder, OrderID: "ORD-5002", Urgency: UrgencyMedium, Confidence: 0.85}},
		{"delayed order raises urgency", "Hello", "ORD-5003 still not here", Result{Category: CategoryOrder, OrderID: "ORD-5003", Urgency: UrgencyHigh, Confidence: 0.9}},
		{"lost order on billing text", "Refund", "ORD-5004 is lost", Result{Category: CategoryOrder, OrderID: "ORD-5004", Urgency: UrgencyHigh, Confidence: 0.9}},
		{"unknown order dropped", "Where", "my order ORD-0001", Result{Category: CategoryOrder, Urgency: UrgencyMedium, Confidence: 0.85}},
		{"known account", "Login", "ACC-1001 cannot login", Result{Category: CategoryAccount, AccountID: "ACC-1001", Urgency: UrgencyMedium, Confidence: 0.8}},
		{"unknown account dropped", "Login", "ACC-123 cannot login", Result{Category: CategoryAccount, Urgency: UrgencyMedium, Confidence: 0.8}},
		{"outage with active incident", "payments", "the payments page is down", Result{Category: CategoryOutage, Urgency: UrgencyHigh, Confidence: 0.95}},
		{"outage without matching incident", "login", "the login page is down", Result{Category: CategoryOutage, Urgency: UrgencyHigh, Confidence: 0.9}},
		{"no ids", "Hello", "just saying hi", Result{Category: CategoryOther, Urgency: UrgencyLow, Confidence: 0.3}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Fake{Tools: reg}.Classify(context.Background(), Input{Subject: tt.subject, Body: tt.body, Source: cases.SourceForm})
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("got %+v want %+v", got, tt.want)
			}
		})
	}
}

// Rejected model values must not reach the error (and so the logs): they can
// echo case text.
func TestValidateDoesNotEchoModelValues(t *testing.T) {
	const leak = "customer-text-should-not-appear"
	for _, r := range []Result{
		{Category: leak, Urgency: "low", Confidence: 0.5},
		{Category: CategoryOther, Urgency: leak, Confidence: 0.5},
	} {
		err := r.Validate()
		if err == nil || strings.Contains(err.Error(), leak) {
			t.Fatalf("err = %v", err)
		}
	}
}
