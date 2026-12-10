package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/eventbridge"
	ebtypes "github.com/aws/aws-sdk-go-v2/service/eventbridge/types"
	awssqs "github.com/aws/aws-sdk-go-v2/service/sqs"
)

// EventBridgeAPI is the subset of the EventBridge client used here.
type EventBridgeAPI interface {
	PutEvents(ctx context.Context, in *eventbridge.PutEventsInput, opts ...func(*eventbridge.Options)) (*eventbridge.PutEventsOutput, error)
}

// EventBridge publishes to a named event bus.
type EventBridge struct {
	API     EventBridgeAPI
	BusName string
}

var _ Publisher = (*EventBridge)(nil)

// Publish implements Publisher. A partial failure (FailedEntryCount > 0) is an error.
func (p *EventBridge) Publish(ctx context.Context, detailType string, detail []byte) error {
	out, err := p.API.PutEvents(ctx, &eventbridge.PutEventsInput{Entries: []ebtypes.PutEventsRequestEntry{{
		EventBusName: aws.String(p.BusName), Source: aws.String(Source),
		DetailType: aws.String(detailType), Detail: aws.String(string(detail)),
	}}})
	if err != nil {
		return fmt.Errorf("eventbridge put events: %w", err)
	}
	if out.FailedEntryCount > 0 {
		msg := "unknown"
		if len(out.Entries) > 0 && out.Entries[0].ErrorCode != nil {
			msg = aws.ToString(out.Entries[0].ErrorCode) + ": " + aws.ToString(out.Entries[0].ErrorMessage)
		}
		return errors.New("eventbridge put events: entry failed: " + msg)
	}
	return nil
}

// SQSAPI is the subset of the SQS client used by the local adapter.
type SQSAPI interface {
	GetQueueUrl(ctx context.Context, in *awssqs.GetQueueUrlInput, opts ...func(*awssqs.Options)) (*awssqs.GetQueueUrlOutput, error)
	SendMessage(ctx context.Context, in *awssqs.SendMessageInput, opts ...func(*awssqs.Options)) (*awssqs.SendMessageOutput, error)
}

// LocalQueue is the local stand-in for the bus: it sends the same envelope
// EventBridge would deliver to a target to an SQS queue (ElasticMQ).
type LocalQueue struct {
	API       SQSAPI
	QueueName string
	Now       func() time.Time
}

var _ Publisher = (*LocalQueue)(nil)

// Publish implements Publisher.
func (p *LocalQueue) Publish(ctx context.Context, detailType string, detail []byte) error {
	now := time.Now
	if p.Now != nil {
		now = p.Now
	}
	env, err := NewEnvelope(detailType, detail, now())
	if err != nil {
		return err
	}
	body, err := json.Marshal(env)
	if err != nil {
		return fmt.Errorf("encode envelope: %w", err)
	}
	u, err := p.API.GetQueueUrl(ctx, &awssqs.GetQueueUrlInput{QueueName: aws.String(p.QueueName)})
	if err != nil {
		return fmt.Errorf("resolve bus-out queue: %w", err)
	}
	if _, err := p.API.SendMessage(ctx, &awssqs.SendMessageInput{QueueUrl: u.QueueUrl, MessageBody: aws.String(string(body))}); err != nil {
		return fmt.Errorf("send to bus-out queue: %w", err)
	}
	return nil
}
