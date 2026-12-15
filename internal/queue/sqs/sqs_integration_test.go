//go:build integration

package sqs

import (
	"context"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awssqs "github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/pfsantosdasilva/cx-case-pipeline/internal/awsx"
	"github.com/pfsantosdasilva/cx-case-pipeline/internal/config"
)

// Requires `docker compose up -d --wait`.
func TestEnqueueAgainstElasticMQ(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "local")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "local")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cl, err := awsx.NewClients(ctx, config.Config{Region: "us-east-1", SQSEndpoint: "http://localhost:9324"})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("sends case id", func(t *testing.T) {
		q := New(cl.SQS, "cases")
		if err := q.Enqueue(ctx, "01TESTCASEID"); err != nil {
			t.Fatal(err)
		}
		url, err := q.queueURL(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out, err := cl.SQS.ReceiveMessage(ctx, &awssqs.ReceiveMessageInput{
			QueueUrl: aws.String(url), MaxNumberOfMessages: 10, WaitTimeSeconds: 2, VisibilityTimeout: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, m := range out.Messages {
			if aws.ToString(m.Body) == `{"case_id":"01TESTCASEID"}` {
				found = true
			}
			_, _ = cl.SQS.DeleteMessage(ctx, &awssqs.DeleteMessageInput{QueueUrl: aws.String(url), ReceiptHandle: m.ReceiptHandle})
		}
		if !found {
			t.Fatalf("message not received: %+v", out.Messages)
		}
	})

	t.Run("missing queue", func(t *testing.T) {
		if err := New(cl.SQS, "does-not-exist").Enqueue(ctx, "x"); err == nil {
			t.Fatal("want error")
		}
	})
}
