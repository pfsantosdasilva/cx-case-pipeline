// Command api runs the HTTP API as a Lambda (API Gateway HTTP API) or as a local server.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aws/aws-lambda-go/lambda"

	"github.com/pfsantosdasilva/cx-case-pipeline/internal/awsx"
	"github.com/pfsantosdasilva/cx-case-pipeline/internal/bus"
	"github.com/pfsantosdasilva/cx-case-pipeline/internal/config"
	"github.com/pfsantosdasilva/cx-case-pipeline/internal/httpapi"
	"github.com/pfsantosdasilva/cx-case-pipeline/internal/intake"
	"github.com/pfsantosdasilva/cx-case-pipeline/internal/lambdahttp"
	sqsqueue "github.com/pfsantosdasilva/cx-case-pipeline/internal/queue/sqs"
	"github.com/pfsantosdasilva/cx-case-pipeline/internal/ratelimit"
	"github.com/pfsantosdasilva/cx-case-pipeline/internal/store/dynamo"
	"github.com/pfsantosdasilva/cx-case-pipeline/internal/version"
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
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if cfg.WebhookSecret == "" || cfg.OriginAuth == "" ||
		(cfg.AgentPasswordHash == "" && cfg.AgentPasswordHashParam != "") ||
		(cfg.SessionKey == "" && cfg.SessionKeyParam != "") {
		secrets, err := awsx.NewSSMSecrets(ctx, cfg.Region)
		if err != nil {
			return err
		}
		if cfg, err = config.ResolveSecret(ctx, cfg, secrets); err != nil {
			return err
		}
		if cfg, err = config.ResolveAgentSecrets(ctx, cfg, secrets); err != nil {
			return err
		}
	}
	if cfg.AgentPasswordHash == "" || cfg.SessionKey == "" {
		logger.Warn("agent login not configured: /agent/* and /v1/agent/* answer 503")
	}

	clients, err := awsx.NewClients(ctx, cfg)
	if err != nil {
		return err
	}
	clientSalt := intake.DeriveClientSalt([]byte(cfg.SessionKey))
	repo := dynamo.New(clients.DynamoDB, cfg.CasesTable)
	queue := sqsqueue.New(clients.SQS, cfg.SQSQueueName)
	api := httpapi.New(httpapi.Options{
		Webhook: &intake.Handler{
			Repo:   repo,
			Queue:  queue,
			Secret: []byte(cfg.WebhookSecret),
			Logger: logger,
		},
		Form: &intake.FormHandler{
			Repo:       repo,
			Queue:      queue,
			Limiter:    dynamo.NewLimiter(clients.DynamoDB, cfg.CasesTable, cfg.FormRateLimit, cfg.FormRateWindow),
			DailyCap:   dynamo.NewLimiter(clients.DynamoDB, cfg.CasesTable, cfg.FormDailyCap, 24*time.Hour),
			ClientSalt: clientSalt,
			Logger:     logger,
		},
		Cases: repo,
		Agent: &httpapi.AgentAuth{
			Username:       cfg.AgentUsername,
			PasswordHash:   cfg.AgentPasswordHash,
			SessionKey:     []byte(cfg.SessionKey),
			InsecureCookie: cfg.AgentInsecureCookie,
			Sessions:       dynamo.NewSessions(clients.DynamoDB, cfg.CasesTable),
			Limiter: ratelimit.Prefixed{
				Next:   dynamo.NewLimiter(clients.DynamoDB, cfg.CasesTable, cfg.LoginRateLimit, cfg.LoginRateWindow),
				Prefix: "login:",
			},
			ClientSalt: clientSalt,
		},
		Relay:   &bus.Relay{Outbox: repo, Publisher: awsx.NewPublisher(clients, cfg), Logger: logger},
		Requeue: queue,
		Checkers: []httpapi.Checker{
			awsx.DynamoDBChecker{Client: clients.DynamoDB, TableName: cfg.CasesTable},
			awsx.SQSChecker{Client: clients.SQS, QueueName: cfg.SQSQueueName},
		},
		Logger: logger,
	})
	// The whole mux, health checks included, is reachable only through Cloudflare.
	// SecurityHeaders is outermost so even the origin-check 403 carries the headers.
	handler := httpapi.SecurityHeaders(httpapi.RequireOrigin([]byte(cfg.OriginAuth), api))

	if os.Getenv("AWS_LAMBDA_RUNTIME_API") != "" {
		logger.Info("starting lambda", "version", version.Version)
		lambda.StartWithOptions(lambdahttp.Handler(handler), lambda.WithContext(ctx))
		return nil
	}

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		logger.Info("listening", "addr", cfg.HTTPAddr, "version", version.Version)
		errCh <- srv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}
	logger.Info("shutting down")
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
