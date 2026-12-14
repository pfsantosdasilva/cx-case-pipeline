// Command costcheck fails when a Terraform plan (JSON) contains a resource
// type from the forbidden list (GUIDELINES section 2) or a Lambda function
// without a short-retention log group.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

const maxRetentionDays = 14

type plan struct {
	ResourceChanges []resourceChange `json:"resource_changes"`
}

type resourceChange struct {
	Address string `json:"address"`
	Type    string `json:"type"`
	Change  struct {
		Actions []string       `json:"actions"`
		After   map[string]any `json:"after"`
	} `json:"change"`
}

var forbiddenExact = map[string]bool{
	"aws_nat_gateway":          true,
	"aws_lb":                   true,
	"aws_alb":                  true,
	"aws_db_instance":          true,
	"aws_rds_cluster":          true,
	"aws_elasticsearch_domain": true,
	"aws_ecs_service":          true,
	"aws_kinesis_stream":       true,
	"aws_instance":             true,
	"aws_eip":                  true,
	"aws_guardduty_detector":   true,
	"aws_connect_phone_number": true,
}

var forbiddenPrefixes = []string{
	"aws_elasticache_", "aws_opensearch", "aws_eks_", "aws_inspector", "aws_securityhub_",
}

func main() {
	path := "dist/tf.plan.json"
	if len(os.Args) > 1 {
		path = os.Args[1]
	}
	f, err := os.Open(path) //nolint:gosec // operator-supplied CLI argument
	if err != nil {
		fmt.Fprintln(os.Stderr, "cost-check:", err)
		os.Exit(2)
	}
	defer func() { _ = f.Close() }()
	problems, err := check(f)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cost-check:", err)
		os.Exit(2)
	}
	if len(problems) > 0 {
		fmt.Fprintln(os.Stderr, "cost-check FAILED:")
		for _, p := range problems {
			fmt.Fprintln(os.Stderr, " -", p)
		}
		os.Exit(1)
	}
	fmt.Println("cost-check ok")
}

// check returns one message per violation found in the plan JSON.
func check(r io.Reader) ([]string, error) {
	var p plan
	if err := json.NewDecoder(r).Decode(&p); err != nil {
		return nil, fmt.Errorf("decode plan: %w", err)
	}
	var problems []string
	logRetention := map[string]float64{} // log group name -> retention days
	type fn struct {
		addr, name string
		reserved   float64 // -1 = unreserved or unknown
	}
	var lambdas []fn

	for _, rc := range p.ResourceChanges {
		if isDelete(rc.Change.Actions) {
			continue
		}
		after := rc.Change.After
		if reason := forbidden(rc.Type, after); reason != "" {
			problems = append(problems, fmt.Sprintf("%s: %s", rc.Address, reason))
		}
		switch rc.Type {
		case "aws_cloudwatch_log_group":
			name, _ := after["name"].(string)
			days, _ := after["retention_in_days"].(float64)
			logRetention[name] = days
		case "aws_lambda_function":
			name, _ := after["function_name"].(string)
			reserved := float64(-1)
			if v, ok := after["reserved_concurrent_executions"].(float64); ok {
				reserved = v
			}
			lambdas = append(lambdas, fn{rc.Address, name, reserved})
		}
	}
	for _, l := range lambdas {
		if l.reserved < 1 {
			problems = append(problems, fmt.Sprintf("%s: reserved_concurrent_executions must be >= 1 (0 is the kill switch, never a Terraform value)", l.addr))
		}
		days, ok := logRetention["/aws/lambda/"+l.name]
		switch {
		case l.name == "":
			problems = append(problems, fmt.Sprintf("%s: function_name is not known at plan time, cannot match its log group", l.addr))
		case !ok:
			problems = append(problems, fmt.Sprintf("%s: no aws_cloudwatch_log_group named /aws/lambda/%s", l.addr, l.name))
		case days < 1 || days > maxRetentionDays:
			problems = append(problems, fmt.Sprintf("%s: log group retention must be 1-%d days, got %v", l.addr, maxRetentionDays, days))
		}
	}
	sort.Strings(problems)
	return problems, nil
}

func isDelete(actions []string) bool {
	return len(actions) == 1 && (actions[0] == "delete")
}

func forbidden(typ string, after map[string]any) string {
	if forbiddenExact[typ] {
		return "forbidden resource type " + typ
	}
	for _, pre := range forbiddenPrefixes {
		if strings.HasPrefix(typ, pre) {
			return "forbidden resource type " + typ
		}
	}
	switch typ {
	case "aws_vpc_endpoint":
		if t, _ := after["vpc_endpoint_type"].(string); t == "Interface" {
			return "forbidden Interface VPC endpoint"
		}
	case "aws_lambda_function":
		if vc, ok := after["vpc_config"].([]any); ok && len(vc) > 0 {
			return "Lambda must run outside a VPC (vpc_config set)"
		}
	}
	return ""
}
