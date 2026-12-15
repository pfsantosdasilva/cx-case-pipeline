//go:build integration

package events

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awssqs "github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/pfsantosdasilva/cx-case-pipeline/internal/awsx"
	"github.com/pfsantosdasilva/cx-case-pipeline/internal/cases"
	"github.com/pfsantosdasilva/cx-case-pipeline/internal/config"
	sqsqueue "github.com/pfsantosdasilva/cx-case-pipeline/internal/queue/sqs"
	"github.com/pfsantosdasilva/cx-case-pipeline/internal/store/dynamo"
	"github.com/pfsantosdasilva/cx-case-pipeline/internal/worker"
)

// Requires `docker compose up -d --wait` (DynamoDB Local and ElasticMQ).
func TestIncidentEventCreatesOneCaseAgainstComposeStack(t *testing.T) {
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
	table := fmt.Sprintf("events-test-%d", time.Now().UnixNano())
	if err := dynamo.EnsureTable(ctx, cl.DynamoDB, table); err != nil {
		t.Fatal(err)
	}
	repo := dynamo.New(cl.DynamoDB, table)
	eventsQ := sqsqueue.New(cl.SQS, "events")
	h := &Handler{Repo: repo, Queue: sqsqueue.New(cl.SQS, "cases"), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}

	id := fmt.Sprintf("evt-it-%d", time.Now().UnixNano())
	detail := json.RawMessage(strings.Replace(string(sample(t, "incident.detected")), `"evt-0001"`, `"`+id+`"`, 1))
	body := envelope(t, id, "cx.incident-service", IncidentDetected, detail)
	// The same event delivered twice, as SQS may do.
	qurl, err := cl.SQS.GetQueueUrl(ctx, &awssqs.GetQueueUrlInput{QueueName: aws.String("events")})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := cl.SQS.SendMessage(ctx, &awssqs.SendMessageInput{QueueUrl: qurl.QueueUrl, MessageBody: aws.String(body)}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 3; i++ {
		if _, err := worker.PollOnce(ctx, eventsQ, h, slog.Default(), 1); err != nil {
			t.Fatal(err)
		}
	}
	want, err := Map([]byte(body), nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := repo.Get(ctx, want.ID)
	if err != nil || got.Source != cases.SourceEvent || got.Status != cases.StatusReceived {
		t.Fatalf("case = %+v, err = %v", got, err)
	}
	list, err := repo.List(ctx, nil, 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("cases = %+v, err = %v", list, err)
	}
}
