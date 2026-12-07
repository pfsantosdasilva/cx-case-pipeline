//go:build integration

package worker

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/awsx"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/classify"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/config"
	sqsqueue "github.com/PaulinhoEletron/cx-case-pipeline/internal/queue/sqs"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/store/dynamo"
)

// Requires `docker compose up -d --wait` (DynamoDB Local and ElasticMQ).
func TestEnqueuePollClassifyAgainstComposeStack(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "local")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "local")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cl, err := awsx.NewClients(ctx, config.Config{
		Region: "us-east-1", DynamoDBEndpoint: "http://localhost:8000", SQSEndpoint: "http://localhost:9324",
	})
	if err != nil {
		t.Fatal(err)
	}
	table := fmt.Sprintf("worker-test-%d", time.Now().UnixNano())
	if err := dynamo.EnsureTable(ctx, cl.DynamoDB, table); err != nil {
		t.Fatal(err)
	}
	repo := dynamo.New(cl.DynamoDB, table)
	c, err := cases.New(cases.NewInput{Source: cases.SourceForm, Subject: "Refund please", Body: "Charge twice on ACC-42"},
		time.Now, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	q := sqsqueue.New(cl.SQS, "cases")
	if err := q.Enqueue(ctx, c.ID); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := &Handler{Repo: repo, Classifier: classify.Fake{}, Logger: logger}
	for i := 0; i < 5; i++ {
		got, err := repo.Get(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status == cases.StatusAutoReplied {
			if got.Category != "billing" {
				t.Fatalf("category = %q", got.Category)
			}
			hist, err := repo.ListHistory(ctx, c.ID)
			if err != nil || len(hist) != 2 || hist[0].Kind != cases.KindClassified || hist[0].Data["account_id"] != "ACC-42" ||
				hist[1].Kind != cases.KindRuleApplied || hist[1].Data["rule"] != "known_billing" {
				t.Fatalf("history = %+v, err = %v", hist, err)
			}
			return
		}
		if _, err := PollOnce(ctx, q, h, logger, 1); err != nil {
			t.Fatal(err)
		}
	}
	t.Fatal("case was not auto-replied")
}
