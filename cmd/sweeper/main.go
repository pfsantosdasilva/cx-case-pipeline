// Command sweeper re-publishes case events stuck in the outbox: a scheduled
// Lambda in AWS (every 15 minutes), a single run against the compose stack
// locally (make sweep).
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
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/config"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/store/dynamo"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/version"
)

const (
	// minAge leaves in-flight requests alone: a fresh item is still being
	// flushed by the request or message that staged it.
	minAge = 2 * time.Minute
	// batch bounds one run.
	batch = 100
	// runTimeout bounds a local run; on Lambda the context carries the deadline.
	runTimeout = 30 * time.Second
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
	cfg, err := config.LoadSweeper(os.Getenv)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	clients, err := awsx.NewClients(ctx, cfg)
	if err != nil {
		return err
	}
	repo := dynamo.New(clients.DynamoDB, cfg.CasesTable)
	relay := &bus.Relay{Outbox: repo, Publisher: awsx.NewPublisher(clients, cfg), Logger: logger}
	status := func(ctx context.Context, id string) (cases.Status, error) {
		c, err := repo.Get(ctx, id)
		if err != nil {
			return "", err
		}
		return c.Status, nil
	}
	sweep := func(ctx context.Context) error {
		n, err := relay.Sweep(ctx, time.Now().Add(-minAge), batch, status)
		logger.InfoContext(ctx, "sweep done", "published", n, "failed", err != nil, "version", version.Version)
		return err
	}

	if os.Getenv("AWS_LAMBDA_RUNTIME_API") != "" {
		// The Lambda context already carries the function timeout (30 s).
		lambda.StartWithOptions(func(ctx context.Context, _ any) error { return sweep(ctx) }, lambda.WithContext(ctx))
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	return sweep(ctx)
}
