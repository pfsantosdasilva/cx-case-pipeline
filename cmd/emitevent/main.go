// Command emitevent sends a sample cx-bus event to the local events queue,
// wrapped in the EventBridge envelope that EventBridge delivers to SQS.
// It refuses to run without SQS_ENDPOINT so it never touches real AWS.
//
// usage: emitevent <incident.detected|handoff.requested> [event-id]
package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awssqs "github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/PaulinhoEletron/cx-case-pipeline/contracts"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/awsx"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/config"
)

var sources = map[string]string{
	"incident.detected": "cx.incident-service",
	"handoff.requested": "cx.chat-handoff",
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "emitevent:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) < 1 || len(args) > 2 {
		return errors.New("usage: emitevent <incident.detected|handoff.requested> [event-id]")
	}
	name := args[0]
	source, ok := sources[name]
	if !ok {
		return fmt.Errorf("unknown event %q", name)
	}
	id := ""
	if len(args) == 2 {
		id = args[1]
	}
	if id == "" {
		var err error
		if id, err = cases.NewID(time.Now(), rand.Reader); err != nil {
			return err
		}
	}
	cfg, err := config.LoadEvents(os.Getenv)
	if err != nil {
		return err
	}
	if cfg.SQSEndpoint == "" {
		return errors.New("SQS_ENDPOINT is empty: refusing to run against real AWS")
	}
	sample, err := contracts.FS.ReadFile("events/samples/" + name + ".json")
	if err != nil {
		return err
	}
	// The pipeline keys cases on detail.event_id, so the id goes there too:
	// a fresh id makes a new case, ID=<id> repeats one.
	var fields map[string]any
	if err := json.Unmarshal(sample, &fields); err != nil {
		return err
	}
	fields["event_id"] = id
	detail, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{
		"version":     "0",
		"id":          id,
		"detail-type": name,
		"source":      source,
		"time":        time.Now().UTC().Format(time.RFC3339),
		"detail":      json.RawMessage(detail),
	})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	clients, err := awsx.NewClients(ctx, cfg)
	if err != nil {
		return err
	}
	url, err := clients.SQS.GetQueueUrl(ctx, &awssqs.GetQueueUrlInput{QueueName: aws.String(cfg.EventsQueueName)})
	if err != nil {
		return fmt.Errorf("resolve queue: %w", err)
	}
	if _, err := clients.SQS.SendMessage(ctx, &awssqs.SendMessageInput{QueueUrl: url.QueueUrl, MessageBody: aws.String(string(body))}); err != nil {
		return fmt.Errorf("send: %w", err)
	}
	fmt.Printf("sent %s id=%s\n", name, id)
	return nil
}
