package worker

import (
	"context"
	"log/slog"
	"time"

	"github.com/aws/aws-lambda-go/events"
)

// Source is a queue that can be polled, used for local runs where no Lambda
// event source mapping exists.
type Source interface {
	Receive(ctx context.Context, waitSeconds int32) ([]events.SQSMessage, error)
	Delete(ctx context.Context, receiptHandle string) error
}

// BatchHandler processes one SQS batch (implemented by Handler and by the
// events consumer).
type BatchHandler interface {
	Handle(ctx context.Context, ev events.SQSEvent) (events.SQSEventResponse, error)
}

// PollOnce receives one batch, runs h on it and deletes the messages that are
// not in BatchItemFailures, like the Lambda SQS integration does. It returns
// the number of messages received.
func PollOnce(ctx context.Context, src Source, h BatchHandler, logger *slog.Logger, waitSeconds int32) (int, error) {
	msgs, err := src.Receive(ctx, waitSeconds)
	if err != nil || len(msgs) == 0 {
		return 0, err
	}
	resp, err := h.Handle(ctx, events.SQSEvent{Records: msgs})
	if err != nil {
		return len(msgs), err
	}
	failed := map[string]bool{}
	for _, f := range resp.BatchItemFailures {
		failed[f.ItemIdentifier] = true
	}
	for _, m := range msgs {
		if failed[m.MessageId] {
			continue
		}
		if err := src.Delete(ctx, m.ReceiptHandle); err != nil {
			logger.WarnContext(ctx, "delete message failed", "message_id", m.MessageId, "error", err.Error())
		}
	}
	return len(msgs), nil
}

// Poll calls PollOnce until ctx is cancelled, backing off briefly after errors.
func Poll(ctx context.Context, src Source, h BatchHandler, logger *slog.Logger) {
	for ctx.Err() == nil {
		if _, err := PollOnce(ctx, src, h, logger, 5); err != nil && ctx.Err() == nil {
			logger.ErrorContext(ctx, "poll failed", "error", err.Error())
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
		}
	}
}
