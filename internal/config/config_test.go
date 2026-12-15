package config

import (
	"strings"
	"testing"
	"time"
)

// testSecret is a fake, low-entropy value that only satisfies the length rule.
var testSecret = strings.Repeat("x", MinWebhookSecretLen)

var testOrigin = strings.Repeat("o", MinWebhookSecretLen)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoad(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		want    Config
		wantErr bool
	}{
		{name: "defaults", env: nil, want: Config{HTTPAddr: ":8080", Region: "us-east-1", SQSQueueName: "cases", CasesTable: "cx-cases", EventBusName: "cx-bus", BusOutQueueName: "bus-out", WebhookSecret: testSecret, OriginAuth: testOrigin, AgentUsername: "agent", FormRateLimit: 5, FormRateWindow: 10 * time.Minute, FormDailyCap: 200, LoginRateLimit: 5, LoginRateWindow: time.Minute}},
		{
			name: "overrides",
			env: map[string]string{
				"HTTP_ADDR": "127.0.0.1:9000", "AWS_REGION": "eu-west-1",
				"DYNAMODB_ENDPOINT": "http://localhost:8000", "SQS_ENDPOINT": "http://localhost:9324", "SQS_QUEUE_NAME": "q", "CASES_TABLE": "t-cases",
			},
			want: Config{HTTPAddr: "127.0.0.1:9000", Region: "eu-west-1", DynamoDBEndpoint: "http://localhost:8000", SQSEndpoint: "http://localhost:9324", SQSQueueName: "q", CasesTable: "t-cases", EventBusName: "cx-bus", BusOutQueueName: "bus-out", WebhookSecret: testSecret, OriginAuth: testOrigin, AgentUsername: "agent", FormRateLimit: 5, FormRateWindow: 10 * time.Minute, FormDailyCap: 200, LoginRateLimit: 5, LoginRateWindow: time.Minute},
		},
		{name: "missing secret", env: map[string]string{"WEBHOOK_SECRET": ""}, wantErr: true},
		{
			name: "secret from ssm param",
			env:  map[string]string{"WEBHOOK_SECRET": "", "WEBHOOK_SECRET_PARAM": "/p/s"},
			want: Config{HTTPAddr: ":8080", Region: "us-east-1", SQSQueueName: "cases", CasesTable: "cx-cases", EventBusName: "cx-bus", BusOutQueueName: "bus-out", WebhookSecretParam: "/p/s", OriginAuth: testOrigin, AgentUsername: "agent", FormRateLimit: 5, FormRateWindow: 10 * time.Minute, FormDailyCap: 200, LoginRateLimit: 5, LoginRateWindow: time.Minute},
		},
		{name: "missing origin auth", env: map[string]string{"ORIGIN_AUTH": ""}, wantErr: true},
		{name: "short origin auth", env: map[string]string{"ORIGIN_AUTH": "too-short"}, wantErr: true},
		{
			name: "origin auth from ssm param",
			env:  map[string]string{"ORIGIN_AUTH": "", "ORIGIN_AUTH_PARAM": "/p/o"},
			want: Config{HTTPAddr: ":8080", Region: "us-east-1", SQSQueueName: "cases", CasesTable: "cx-cases", EventBusName: "cx-bus", BusOutQueueName: "bus-out", WebhookSecret: testSecret, OriginAuthParam: "/p/o", AgentUsername: "agent", FormRateLimit: 5, FormRateWindow: 10 * time.Minute, FormDailyCap: 200, LoginRateLimit: 5, LoginRateWindow: time.Minute},
		},
		{name: "short secret", env: map[string]string{"WEBHOOK_SECRET": "too-short"}, wantErr: true},
		{name: "bad addr", env: map[string]string{"HTTP_ADDR": "8080"}, wantErr: true},
		{name: "bad region", env: map[string]string{"AWS_REGION": "nowhere"}, wantErr: true},
		{name: "bad endpoint", env: map[string]string{"SQS_ENDPOINT": "localhost:9324"}, wantErr: true},
		{name: "bad table", env: map[string]string{"CASES_TABLE": "a b"}, wantErr: true},
		{name: "bad rate limit", env: map[string]string{"FORM_RATE_LIMIT": "0"}, wantErr: true},
		{name: "bad daily cap", env: map[string]string{"FORM_DAILY_CAP": "0"}, wantErr: true},
		{name: "bad login limit", env: map[string]string{"LOGIN_RATE_LIMIT": "x"}, wantErr: true},
		{name: "bad login window", env: map[string]string{"LOGIN_RATE_WINDOW": "0s"}, wantErr: true},
		{name: "bad rate window", env: map[string]string{"FORM_RATE_WINDOW": "soon"}, wantErr: true},
		{name: "bad queue", env: map[string]string{"SQS_QUEUE_NAME": "a b"}, wantErr: true},
		{name: "short session key", env: map[string]string{"SESSION_KEY": "short"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := map[string]string{"WEBHOOK_SECRET": testSecret, "ORIGIN_AUTH": testOrigin}
			for k, v := range tt.env {
				m[k] = v
			}
			got, err := Load(env(m))
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && got != tt.want {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestLoadWorker(t *testing.T) {
	c, err := LoadWorker(func(k string) string {
		return map[string]string{"CASES_TABLE": "my-table", "SQS_QUEUE_NAME": "q1"}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.CasesTable != "my-table" || c.SQSQueueName != "q1" || c.Region != "us-east-1" {
		t.Fatalf("config = %+v", c)
	}
	if c.EventBusName != "cx-bus" || c.BusOutQueueName != "bus-out" {
		t.Fatalf("bus defaults = %+v", c)
	}
	if _, err := LoadWorker(func(k string) string { return map[string]string{"EVENT_BUS_NAME": "a b"}[k] }); err == nil {
		t.Fatal("want error for bad bus name")
	}
	if _, err := LoadWorker(func(k string) string { return map[string]string{"SQS_ENDPOINT": "nope"}[k] }); err == nil {
		t.Fatal("want error for bad endpoint")
	}
}

func TestLoadWorkerLLM(t *testing.T) {
	c, err := LoadWorker(func(string) string { return "" })
	if err != nil || c.LLMProvider != "fake" || c.LLMDailyLimit != 200 || c.LLMSourceDailyLimit != 100 || c.BedrockModelID != "amazon.nova-micro-v1:0" {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	for _, env := range []map[string]string{{"LLM_PROVIDER": "gpt"}, {"LLM_DAILY_LIMIT": "0"}, {"LLM_SOURCE_DAILY_LIMIT": "x"}, {"BEDROCK_MODEL_ID": "a b"}} {
		if _, err := LoadWorker(func(k string) string { return env[k] }); err == nil {
			t.Errorf("%v accepted", env)
		}
	}
}
