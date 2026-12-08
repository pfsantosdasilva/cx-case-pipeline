package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

func newTestRegistry(t *testing.T) *Registry {
	t.Helper()
	r, err := NewRegistry(func() time.Time { return testNow })
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestCall(t *testing.T) {
	r := newTestRegistry(t)
	tests := []struct {
		name, tool, input string
		wantErr           bool
		wantContains      string
	}{
		{"account found", "get_account", `{"account_id":"ACC-1003"}`, false, `"status":"past_due"`},
		{"account not found", "get_account", `{"account_id":"ACC-9999"}`, true, "not found"},
		{"account bad id", "get_account", `{"account_id":"acc-1"}`, true, "must look like"},
		{"account injection id", "get_account", `{"account_id":"ACC-1001; drop"}`, true, "must look like"},
		{"account unknown field", "get_account", `{"account_id":"ACC-1001","x":1}`, true, "invalid input"},
		{"account missing field", "get_account", `{}`, true, "must look like"},
		{"account trailing data", "get_account", `{"account_id":"ACC-1001"} {}`, true, "trailing"},
		{"account not json", "get_account", `nope`, true, "invalid input"},
		{"order found", "get_order", `{"order_id":"ORD-5003"}`, false, `"status":"delayed"`},
		{"order shipped_at", "get_order", `{"order_id":"ORD-5002"}`, false, `"shipped_at":"2026-12-07T16:00:00Z"`},
		{"order unshipped", "get_order", `{"order_id":"ORD-5005"}`, false, `"shipped_at":null`},
		{"order not found", "get_order", `{"order_id":"ORD-0000"}`, true, "not found"},
		{"order bad id", "get_order", `{"order_id":"5001"}`, true, "must look like"},
		{"order unknown field", "get_order", `{"order_id":"ORD-5001","account_id":"x"}`, true, "invalid input"},
		{"incidents all", "recent_incidents", `{}`, false, "INC-9001"},
		{"incidents empty input", "recent_incidents", ``, false, "INC-9001"},
		{"incidents service", "recent_incidents", `{"service":"shipping"}`, false, "INC-9003"},
		{"incidents none for service", "recent_incidents", `{"service":"login"}`, false, `{"incidents":[]}`},
		{"incidents bad service", "recent_incidents", `{"service":"Pay ments"}`, true, "must be a lowercase"},
		{"incidents unknown field", "recent_incidents", `{"since":"1h"}`, true, "invalid input"},
		{"unknown tool", "delete_everything", `{}`, true, "unknown tool"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out, err := r.Call(context.Background(), tc.tool, json.RawMessage(tc.input))
			if tc.wantErr {
				if !errors.Is(err, ErrTool) || !strings.Contains(err.Error(), tc.wantContains) {
					t.Fatalf("err = %v, want ErrTool containing %q", err, tc.wantContains)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !json.Valid(out) || len(out) > MaxResultBytes || !strings.Contains(string(out), tc.wantContains) {
				t.Fatalf("bad output %s", out)
			}
		})
	}
}

func TestIncidentsLast24h(t *testing.T) {
	out, err := newTestRegistry(t).Call(context.Background(), "recent_incidents", nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "INC-9004") {
		t.Fatalf("incident older than 24h returned: %s", out)
	}
}

func TestCallCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := newTestRegistry(t).Call(ctx, "get_order", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestSpecs(t *testing.T) {
	specs := newTestRegistry(t).Specs()
	if len(specs) != 3 {
		t.Fatalf("got %d specs", len(specs))
	}
	for _, s := range specs {
		if s.Name == "" || s.Description == "" || !json.Valid(s.Schema) {
			t.Fatalf("bad spec %+v", s)
		}
	}
}
