package bedrock

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/document"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/aws/smithy-go"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/classify"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/classify/tools"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/ratelimit"
)

type stubAPI struct {
	out *bedrockruntime.ConverseOutput
	err error
	got *bedrockruntime.ConverseInput
}

func (s *stubAPI) Converse(_ context.Context, in *bedrockruntime.ConverseInput, _ ...func(*bedrockruntime.Options)) (*bedrockruntime.ConverseOutput, error) {
	s.got = in
	return s.out, s.err
}

func reply(text string) *bedrockruntime.ConverseOutput {
	return &bedrockruntime.ConverseOutput{Output: &types.ConverseOutputMemberMessage{Value: types.Message{
		Role: types.ConversationRoleAssistant, Content: []types.ContentBlock{&types.ContentBlockMemberText{Value: text}},
	}}}
}

const goodJSON = `{"category":"billing","urgency":"high","confidence":0.9,"order_id":"ORD-1"}`

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

var _ net.Error = timeoutErr{}

func TestClassifyParsing(t *testing.T) {
	tests := []struct {
		name    string
		text    string
		want    classify.Category
		wantErr error
	}{
		{"valid", goodJSON, classify.CategoryBilling, nil},
		{"fenced", "```json\n" + goodJSON + "\n```", classify.CategoryBilling, nil},
		{"invalid json", "I think it is billing", "", classify.ErrInvalidOutput},
		{"wrong enum", `{"category":"spam","urgency":"low","confidence":0.5}`, "", classify.ErrInvalidOutput},
		{"unknown field", `{"category":"other","urgency":"low","confidence":0.5,"x":1}`, "", classify.ErrInvalidOutput},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := New(&stubAPI{out: reply(tc.text)}, "m", nil)
			res, err := c.Classify(t.Context(), classify.Input{Subject: "s", Body: "b"})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if err == nil && res.Category != tc.want {
				t.Fatalf("category = %s", res.Category)
			}
		})
	}
}

func TestClassifyNoMessage(t *testing.T) {
	c := New(&stubAPI{out: &bedrockruntime.ConverseOutput{}}, "m", nil)
	if _, err := c.Classify(t.Context(), classify.Input{}); !errors.Is(err, classify.ErrInvalidOutput) {
		t.Fatalf("err = %v", err)
	}
}

func TestRequest(t *testing.T) {
	api := &stubAPI{out: reply(goodJSON)}
	c := New(api, "model-x", nil)
	in := classify.Input{Subject: strings.Repeat("s", 1000), Body: strings.Repeat("é", 9000), Source: cases.SourceForm}
	if _, err := c.Classify(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	g := api.got
	if *g.ModelId != "model-x" || *g.InferenceConfig.MaxTokens != MaxTokens || *g.InferenceConfig.Temperature != 0 {
		t.Fatalf("bad request config: %+v", g)
	}
	text := g.Messages[0].Content[0].(*types.ContentBlockMemberText).Value
	if n := strings.Count(text, "é"); n != MaxBodyChars {
		t.Fatalf("body chars = %d, want %d", n, MaxBodyChars)
	}
	if n := strings.Count(text, "s"); n > MaxSubjectChars+10 {
		t.Fatalf("subject not truncated: %d", n)
	}
}

func TestErrorClassification(t *testing.T) {
	api := func(code string) error { return &smithy.GenericAPIError{Code: code, Message: "x"} }
	tests := []struct {
		name        string
		err         error
		unavailable bool
	}{
		{"throttling", api("ThrottlingException"), false},
		{"service unavailable", api("ServiceUnavailableException"), false},
		{"internal", api("InternalServerException"), false},
		{"model timeout", api("ModelTimeoutException"), false},
		{"deadline", context.DeadlineExceeded, false},
		{"network timeout", timeoutErr{}, false},
		{"access denied", api("AccessDeniedException"), true},
		{"validation", api("ValidationException"), true},
		{"unknown model", api("ResourceNotFoundException"), true},
		{"unknown error", errors.New("boom"), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(&stubAPI{err: tc.err}, "m", nil).Classify(t.Context(), classify.Input{})
			if err == nil || errors.Is(err, classify.ErrUnavailable) != tc.unavailable {
				t.Fatalf("err = %v, unavailable want %v", err, tc.unavailable)
			}
			if errors.Is(err, classify.ErrInvalidOutput) {
				t.Fatalf("must not be invalid output: %v", err)
			}
		})
	}
}

// scriptAPI replies with the next scripted output and records every request.
type scriptAPI struct {
	outs []*bedrockruntime.ConverseOutput
	reqs []*bedrockruntime.ConverseInput
}

func (s *scriptAPI) Converse(_ context.Context, in *bedrockruntime.ConverseInput, _ ...func(*bedrockruntime.Options)) (*bedrockruntime.ConverseOutput, error) {
	s.reqs = append(s.reqs, in)
	if len(s.reqs) > len(s.outs) {
		return nil, errors.New("script exhausted")
	}
	return s.outs[len(s.reqs)-1], nil
}

func toolUse(id, name string, input map[string]any) *bedrockruntime.ConverseOutput {
	return &bedrockruntime.ConverseOutput{
		StopReason: types.StopReasonToolUse,
		Output: &types.ConverseOutputMemberMessage{Value: types.Message{
			Role: types.ConversationRoleAssistant,
			Content: []types.ContentBlock{&types.ContentBlockMemberToolUse{Value: types.ToolUseBlock{
				ToolUseId: &id, Name: &name, Input: document.NewLazyDocument(input),
			}}},
		}},
	}
}

func newToolRegistry(t *testing.T) *tools.Registry {
	t.Helper()
	r, err := tools.NewRegistry(time.Now)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func lastResult(t *testing.T, req *bedrockruntime.ConverseInput) types.ToolResultBlock {
	t.Helper()
	last := req.Messages[len(req.Messages)-1]
	if last.Role != types.ConversationRoleUser {
		t.Fatalf("last message role = %s", last.Role)
	}
	tr, ok := last.Content[0].(*types.ContentBlockMemberToolResult)
	if !ok {
		t.Fatalf("first block is %T, want toolResult", last.Content[0])
	}
	return tr.Value
}

func TestToolLoopNoToolUse(t *testing.T) {
	api := &scriptAPI{outs: []*bedrockruntime.ConverseOutput{reply(goodJSON)}}
	c := New(api, "m", newToolRegistry(t))
	if _, err := c.Classify(t.Context(), classify.Input{Subject: "s", Body: "b"}); err != nil {
		t.Fatal(err)
	}
	if len(api.reqs) != 1 {
		t.Fatalf("calls = %d, want 1", len(api.reqs))
	}
	cfg := api.reqs[0].ToolConfig
	if cfg == nil || len(cfg.Tools) != 3 {
		t.Fatalf("toolConfig = %+v", cfg)
	}
}

func TestToolLoopOneRound(t *testing.T) {
	api := &scriptAPI{outs: []*bedrockruntime.ConverseOutput{
		toolUse("t1", "get_order", map[string]any{"order_id": "ORD-5003"}),
		reply(`{"category":"order","urgency":"high","confidence":0.9,"order_id":"ORD-5003"}`),
	}}
	c := New(api, "m", newToolRegistry(t))
	res, err := c.Classify(t.Context(), classify.Input{Subject: "s", Body: "ORD-5003"})
	if err != nil {
		t.Fatal(err)
	}
	if res.OrderID != "ORD-5003" || len(api.reqs) != 2 {
		t.Fatalf("res = %+v, calls = %d", res, len(api.reqs))
	}
	second := api.reqs[1]
	if len(second.Messages) != 3 || second.ToolConfig == nil {
		t.Fatalf("second request: %d messages, toolConfig %v", len(second.Messages), second.ToolConfig)
	}
	tr := lastResult(t, second)
	if *tr.ToolUseId != "t1" || tr.Status != types.ToolResultStatusSuccess {
		t.Fatalf("tool result = %+v", tr)
	}
	if _, ok := tr.Content[0].(*types.ToolResultContentBlockMemberJson); !ok {
		t.Fatalf("result content is %T, want JSON block", tr.Content[0])
	}
	// Every call keeps temperature 0 and the token cap.
	for i, r := range api.reqs {
		if *r.InferenceConfig.Temperature != 0 || *r.InferenceConfig.MaxTokens != MaxTokens {
			t.Fatalf("request %d lost its inference config", i)
		}
	}
	// The system prompt never carries tool output.
	sys := second.System[0].(*types.SystemContentBlockMemberText).Value
	if strings.Contains(sys, "ORD-5003") {
		t.Fatal("tool data leaked into the system prompt")
	}
}

func TestToolLoopToolErrorPassedBack(t *testing.T) {
	for _, tc := range []struct {
		name, tool string
		input      map[string]any
	}{
		{"not found", "get_order", map[string]any{"order_id": "ORD-0000"}},
		{"bad input", "get_account", map[string]any{"account_id": "x", "extra": 1}},
		{"unknown tool", "drop_table", map[string]any{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &scriptAPI{outs: []*bedrockruntime.ConverseOutput{toolUse("t1", tc.tool, tc.input), reply(goodJSON)}}
			if _, err := New(api, "m", newToolRegistry(t)).Classify(t.Context(), classify.Input{}); err != nil {
				t.Fatal(err)
			}
			tr := lastResult(t, api.reqs[1])
			if tr.Status != types.ToolResultStatusError {
				t.Fatalf("status = %s, want error", tr.Status)
			}
			if _, ok := tr.Content[0].(*types.ToolResultContentBlockMemberText); !ok {
				t.Fatalf("error content is %T", tr.Content[0])
			}
		})
	}
}

func TestToolLoopMaxRoundsExceeded(t *testing.T) {
	var outs []*bedrockruntime.ConverseOutput
	for i := 0; i < 10; i++ {
		outs = append(outs, toolUse("t", "get_order", map[string]any{"order_id": "ORD-5001"}))
	}
	api := &scriptAPI{outs: outs}
	_, err := New(api, "m", newToolRegistry(t)).Classify(t.Context(), classify.Input{})
	if !errors.Is(err, classify.ErrInvalidOutput) {
		t.Fatalf("err = %v, want ErrInvalidOutput", err)
	}
	if len(api.reqs) != MaxToolRounds+1 {
		t.Fatalf("calls = %d, want %d", len(api.reqs), MaxToolRounds+1)
	}
	// The final call tells the model to answer.
	last := api.reqs[len(api.reqs)-1].Messages
	blocks := last[len(last)-1].Content
	if _, ok := blocks[len(blocks)-1].(*types.ContentBlockMemberText); !ok {
		t.Fatal("final call has no answer-now note")
	}
}

func TestToolLoopFinalAnswerAfterMaxRounds(t *testing.T) {
	var outs []*bedrockruntime.ConverseOutput
	for i := 0; i < MaxToolRounds; i++ {
		outs = append(outs, toolUse("t", "recent_incidents", map[string]any{}))
	}
	outs = append(outs, reply(goodJSON))
	api := &scriptAPI{outs: outs}
	if _, err := New(api, "m", newToolRegistry(t)).Classify(t.Context(), classify.Input{}); err != nil {
		t.Fatal(err)
	}
	if len(api.reqs) != MaxToolRounds+1 {
		t.Fatalf("calls = %d", len(api.reqs))
	}
}

func TestToolUseWithoutRunner(t *testing.T) {
	api := &scriptAPI{outs: []*bedrockruntime.ConverseOutput{toolUse("t", "get_order", nil)}}
	if _, err := New(api, "m", nil).Classify(t.Context(), classify.Input{}); !errors.Is(err, classify.ErrInvalidOutput) {
		t.Fatalf("err = %v", err)
	}
	if api.reqs[0].ToolConfig != nil {
		t.Fatal("toolConfig set without a runner")
	}
}

func TestToolLoopQuotaCountsEveryCall(t *testing.T) {
	q := &classify.Quota{Global: &ratelimit.Memory{Limit: 2, Window: 24 * time.Hour}}
	api := &scriptAPI{outs: []*bedrockruntime.ConverseOutput{
		toolUse("t1", "get_order", map[string]any{"order_id": "ORD-5001"}),
		toolUse("t2", "get_order", map[string]any{"order_id": "ORD-5002"}),
		reply(goodJSON),
	}}
	c := New(api, "m", newToolRegistry(t))
	c.Gate = q.Reserve
	_, err := c.Classify(t.Context(), classify.Input{Source: cases.SourceForm})
	if !errors.Is(err, classify.ErrQuotaExceeded) {
		t.Fatalf("err = %v, want ErrQuotaExceeded", err)
	}
	if len(api.reqs) != 2 {
		t.Fatalf("model calls = %d, want 2 (third denied before the call)", len(api.reqs))
	}
}
