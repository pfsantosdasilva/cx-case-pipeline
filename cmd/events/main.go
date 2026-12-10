// Command events turns cx-bus events into cases: a Lambda behind an event
// source mapping on the events queue in AWS, a long-polling loop against
// ElasticMQ locally.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/aws/aws-lambda-go/lambda"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/awsx"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/config"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/events"
	sqsqueue "github.com/PaulinhoEletron/cx-case-pipeline/internal/queue/sqs"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/store/dynamo"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/version"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/worker"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)
	if err := run(logger); err != nil {
		logger.Error("fatal", "error", err.Error())
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	cfg, err := config.LoadEvents(os.Getenv)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	clients, err := awsx.NewClients(ctx, cfg)
	if err != nil {
		return err
	}
	h := &events.Handler{
		Repo:   dynamo.New(clients.DynamoDB, cfg.CasesTable),
		Queue:  sqsqueue.New(clients.SQS, cfg.SQSQueueName),
		Logger: logger,
	}

	if os.Getenv("AWS_LAMBDA_RUNTIME_API") != "" {
		logger.Info("starting lambda", "version", version.Version)
		lambda.StartWithOptions(h.Handle, lambda.WithContext(ctx))
		return nil
	}

	logger.Info("polling queue", "queue", cfg.EventsQueueName, "version", version.Version)
	worker.Poll(ctx, sqsqueue.New(clients.SQS, cfg.EventsQueueName), h, logger)
	logger.Info("stopped")
	return nil
}
