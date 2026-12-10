// Command worker classifies cases from SQS: a Lambda behind an event source
// mapping in AWS, a long-polling loop against ElasticMQ locally.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aws/aws-lambda-go/lambda"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/awsx"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/bus"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/classify"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/classify/bedrock"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/classify/tools"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/config"
	sqsqueue "github.com/PaulinhoEletron/cx-case-pipeline/internal/queue/sqs"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/store/dynamo"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/version"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/worker"
)

// newClassifier is the single place that picks the classifier. Both providers
// get the same read-only tools and the same daily quota: the fake path wraps
// the call in Quota, Bedrock counts every model call of its tool loop itself.
func newClassifier(ctx context.Context, cfg config.Config, clients *awsx.Clients) (classify.Classifier, error) {
	reg, err := tools.NewRegistry(time.Now)
	if err != nil {
		return nil, err
	}
	const day = 24 * time.Hour
	q := &classify.Quota{
		Global:    dynamo.NewLimiter(clients.DynamoDB, cfg.CasesTable, cfg.LLMDailyLimit, day),
		PerSource: dynamo.NewLimiter(clients.DynamoDB, cfg.CasesTable, cfg.LLMSourceDailyLimit, day),
	}
	if cfg.LLMProvider == "bedrock" {
		br, err := awsx.NewBedrock(ctx, cfg)
		if err != nil {
			return nil, err
		}
		b := bedrock.New(br, cfg.BedrockModelID, reg)
		b.Gate = q.Reserve
		return b, nil
	}
	q.Next = classify.Fake{Tools: reg}
	return q, nil
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)
	if err := run(logger); err != nil {
		logger.Error("fatal", "error", err.Error())
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	cfg, err := config.LoadWorker(os.Getenv)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	clients, err := awsx.NewClients(ctx, cfg)
	if err != nil {
		return err
	}
	clf, err := newClassifier(ctx, cfg, clients)
	if err != nil {
		return err
	}
	repo := dynamo.New(clients.DynamoDB, cfg.CasesTable)
	h := &worker.Handler{
		Repo:       repo,
		Classifier: clf,
		Relay:      &bus.Relay{Outbox: repo, Publisher: awsx.NewPublisher(clients, cfg), Logger: logger},
		Logger:     logger,
	}

	if os.Getenv("AWS_LAMBDA_RUNTIME_API") != "" {
		logger.Info("starting lambda", "version", version.Version)
		lambda.StartWithOptions(h.Handle, lambda.WithContext(ctx))
		return nil
	}

	logger.Info("polling queue", "queue", cfg.SQSQueueName, "version", version.Version)
	worker.Poll(ctx, sqsqueue.New(clients.SQS, cfg.SQSQueueName), h, logger)
	logger.Info("stopped")
	return nil
}
