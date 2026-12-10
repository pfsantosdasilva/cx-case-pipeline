// Package awsx holds AWS SDK adapters: client construction and readiness checkers.
package awsx

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/eventbridge"
	"github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/bus"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/config"
)

// Clients bundles the AWS service clients used by the API.
type Clients struct {
	DynamoDB *dynamodb.Client
	SQS      *sqs.Client
	// EventBridge is used only by the bus publisher; there is no local
	// endpoint for it (see NewPublisher).
	EventBridge *eventbridge.Client
}

// NewBedrock builds a Bedrock runtime client for the configured region.
func NewBedrock(ctx context.Context, cfg config.Config) (*bedrockruntime.Client, error) {
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(cfg.Region))
	if err != nil {
		return nil, fmt.Errorf("load aws config: %w", err)
	}
	return bedrockruntime.NewFromConfig(awsCfg), nil
}

// NewClients builds the clients, honouring local endpoint overrides.
func NewClients(ctx context.Context, cfg config.Config) (*Clients, error) {
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(cfg.Region))
	if err != nil {
		return nil, fmt.Errorf("load aws config: %w", err)
	}
	return &Clients{
		DynamoDB: dynamodb.NewFromConfig(awsCfg, func(o *dynamodb.Options) {
			if cfg.DynamoDBEndpoint != "" {
				o.BaseEndpoint = aws.String(cfg.DynamoDBEndpoint)
			}
		}),
		SQS: sqs.NewFromConfig(awsCfg, func(o *sqs.Options) {
			if cfg.SQSEndpoint != "" {
				o.BaseEndpoint = aws.String(cfg.SQSEndpoint)
			}
		}),
		EventBridge: eventbridge.NewFromConfig(awsCfg),
	}, nil
}

// NewPublisher picks the bus publisher: with a local SQS endpoint the events
// go to the bus-out queue (ElasticMQ), otherwise to the cx-bus event bus.
func NewPublisher(clients *Clients, cfg config.Config) bus.Publisher {
	if cfg.SQSEndpoint != "" {
		return &bus.LocalQueue{API: clients.SQS, QueueName: cfg.BusOutQueueName}
	}
	return &bus.EventBridge{API: clients.EventBridge, BusName: cfg.EventBusName}
}

// DynamoDBChecker verifies DynamoDB is reachable. With TableName set it calls
// DescribeTable (the only read permission the Lambda role has); otherwise it
// lists at most one table (local stack).
type DynamoDBChecker struct {
	Client    *dynamodb.Client
	TableName string
}

// Name implements httpapi.Checker.
func (DynamoDBChecker) Name() string { return "dynamodb" }

// Check describes the table, or lists at most one table when none is named.
func (c DynamoDBChecker) Check(ctx context.Context) error {
	if c.TableName != "" {
		if _, err := c.Client.DescribeTable(ctx, &dynamodb.DescribeTableInput{TableName: aws.String(c.TableName)}); err != nil {
			return fmt.Errorf("dynamodb describe table: %w", err)
		}
		return nil
	}
	_, err := c.Client.ListTables(ctx, &dynamodb.ListTablesInput{Limit: aws.Int32(1)})
	if err != nil {
		return fmt.Errorf("dynamodb list tables: %w", err)
	}
	return nil
}

// SQSChecker verifies the configured queue exists.
type SQSChecker struct {
	Client    *sqs.Client
	QueueName string
}

// Name implements httpapi.Checker.
func (SQSChecker) Name() string { return "sqs" }

// Check resolves the queue URL.
func (c SQSChecker) Check(ctx context.Context) error {
	_, err := c.Client.GetQueueUrl(ctx, &sqs.GetQueueUrlInput{QueueName: aws.String(c.QueueName)})
	if err != nil {
		return fmt.Errorf("sqs get queue url: %w", err)
	}
	return nil
}
