// Command buspeek prints the events waiting in the local bus-out queue (the
// stand-in for cx-bus), one envelope per line. Messages are not deleted: they
// become visible again 2 s after the call. It refuses to
// run without SQS_ENDPOINT so it never touches real AWS.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awssqs "github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/awsx"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/config"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "buspeek:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.LoadEvents(os.Getenv)
	if err != nil {
		return err
	}
	if cfg.SQSEndpoint == "" {
		return errors.New("SQS_ENDPOINT is empty: refusing to run against real AWS")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	clients, err := awsx.NewClients(ctx, cfg)
	if err != nil {
		return err
	}
	u, err := clients.SQS.GetQueueUrl(ctx, &awssqs.GetQueueUrlInput{QueueName: aws.String(cfg.BusOutQueueName)})
	if err != nil {
		return fmt.Errorf("resolve queue: %w", err)
	}
	// Messages stay hidden for 2 s after each receive; keep receiving until a
	// call brings nothing new (an empty queue also ends the loop).
	seen := map[string]bool{}
	for range 10 {
		out, err := clients.SQS.ReceiveMessage(ctx, &awssqs.ReceiveMessageInput{
			QueueUrl: u.QueueUrl, MaxNumberOfMessages: 10, WaitTimeSeconds: 1, VisibilityTimeout: 2,
		})
		if err != nil {
			return fmt.Errorf("receive: %w", err)
		}
		fresh := 0
		for _, m := range out.Messages {
			if id := aws.ToString(m.MessageId); !seen[id] {
				seen[id] = true
				fresh++
				fmt.Println(aws.ToString(m.Body))
			}
		}
		if fresh == 0 {
			break
		}
	}
	fmt.Fprintf(os.Stderr, "%d event(s) in bus-out\n", len(seen))
	return nil
}
