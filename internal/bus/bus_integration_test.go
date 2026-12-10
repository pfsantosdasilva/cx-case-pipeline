//go:build integration

package bus_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awssqs "github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/awsx"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/bus"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/config"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/store/dynamo"
)

// Requires `docker compose up -d --wait` (DynamoDB Local and ElasticMQ).
func TestOutboxAndLocalPublisherAgainstComposeStack(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "local")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "local")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cfg := config.Config{Region: "us-east-1", DynamoDBEndpoint: "http://localhost:8000", SQSEndpoint: "http://localhost:9324",
		BusOutQueueName: "bus-out"}
	cl, err := awsx.NewClients(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	table := fmt.Sprintf("bus-test-%d", time.Now().UnixNano())
	if err := dynamo.EnsureTable(ctx, cl.DynamoDB, table); err != nil {
		t.Fatal(err)
	}
	repo := dynamo.New(cl.DynamoDB, table)
	relay := &bus.Relay{Outbox: repo, Publisher: awsx.NewPublisher(cl, cfg)}

	caseID := fmt.Sprintf("CASE-IT-%d", time.Now().UnixNano())
	d1, _ := bus.ClassifiedDetail(caseID, "billing", "low", 0.9, "human", time.Now())
	d2, _ := bus.ClassifiedDetail(caseID, "order", "high", 0.1, "route", time.Now()) // second stage: ignored
	for _, d := range [][]byte{d1, d2} {
		if err := relay.Stage(ctx, caseID, bus.CaseClassified, d); err != nil {
			t.Fatal(err)
		}
	}
	items, err := repo.ListOutbox(ctx, caseID)
	if err != nil || len(items) != 1 || string(items[0].Detail) != string(d1) {
		t.Fatalf("outbox = %v, err = %v", items, err)
	}
	if err := relay.Flush(ctx, caseID, "classified"); err != nil {
		t.Fatal(err)
	}
	if items, _ = repo.ListOutbox(ctx, caseID); len(items) != 0 {
		t.Fatalf("outbox after flush = %v", items)
	}

	// The envelope is in bus-out (other tests may have left others there).
	u, err := cl.SQS.GetQueueUrl(ctx, &awssqs.GetQueueUrlInput{QueueName: aws.String("bus-out")})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for i := 0; i < 5 && !found; i++ {
		out, err := cl.SQS.ReceiveMessage(ctx, &awssqs.ReceiveMessageInput{QueueUrl: u.QueueUrl, MaxNumberOfMessages: 10, WaitTimeSeconds: 1})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range out.Messages {
			var env bus.Envelope
			if err := json.Unmarshal([]byte(aws.ToString(m.Body)), &env); err != nil {
				t.Fatal(err)
			}
			if env.Source == bus.Source && env.DetailType == bus.CaseClassified && string(env.Detail) == string(d1) {
				found = true
			}
			_, _ = cl.SQS.DeleteMessage(ctx, &awssqs.DeleteMessageInput{QueueUrl: u.QueueUrl, ReceiptHandle: m.ReceiptHandle})
		}
	}
	if !found {
		t.Fatal("envelope not found in bus-out")
	}
}
