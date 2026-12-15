//go:build integration

package awsx

import (
	"context"
	"testing"
	"time"

	"github.com/pfsantosdasilva/cx-case-pipeline/internal/config"
)

// Requires `docker compose up -d --wait` and the local env (see .env.example).
func TestCheckersAgainstCompose(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "local")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "local")
	base := config.Config{
		Region:           "us-east-1",
		DynamoDBEndpoint: "http://localhost:8000",
		SQSEndpoint:      "http://localhost:9324",
		SQSQueueName:     "cases",
	}
	tests := []struct {
		name    string
		mutate  func(*config.Config)
		wantErr bool
		which   string
	}{
		{name: "dynamodb up", which: "dynamodb"},
		{name: "sqs up", which: "sqs"},
		{name: "sqs missing queue", which: "sqs", mutate: func(c *config.Config) { c.SQSQueueName = "does-not-exist" }, wantErr: true},
		{name: "dynamodb wrong port", which: "dynamodb", mutate: func(c *config.Config) { c.DynamoDBEndpoint = "http://localhost:1" }, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := base
			if tt.mutate != nil {
				tt.mutate(&cfg)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cl, err := NewClients(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if tt.which == "dynamodb" {
				err = DynamoDBChecker{Client: cl.DynamoDB}.Check(ctx)
			} else {
				err = SQSChecker{Client: cl.SQS, QueueName: cfg.SQSQueueName}.Check(ctx)
			}
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
