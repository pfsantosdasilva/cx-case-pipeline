package main

import (
	"os"
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	tests := []struct {
		file string
		want []string // substrings, one per expected problem; empty = pass
	}{
		{"ok.json", nil},
		{"delete_ok.json", nil},
		{"forbidden.json", []string{"aws_nat_gateway", "Interface VPC endpoint"}},
		{"long_retention.json", []string{"retention must be"}},
		{"no_log_group.json", []string{"no aws_cloudwatch_log_group"}},
		{"no_reserved.json", []string{"reserved_concurrent_executions"}},
		{"vpc_lambda.json", []string{"outside a VPC"}},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			f, err := os.Open("testdata/" + tt.file)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = f.Close() }()
			got, err := check(f)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("problems = %v, want %d", got, len(tt.want))
			}
			joined := strings.Join(got, "\n")
			for _, w := range tt.want {
				if !strings.Contains(joined, w) {
					t.Errorf("missing %q in %v", w, got)
				}
			}
		})
	}
}

func TestCheckBadJSON(t *testing.T) {
	if _, err := check(strings.NewReader("{")); err == nil {
		t.Fatal("expected error")
	}
}
