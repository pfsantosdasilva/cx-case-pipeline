// Command localsetup creates the local DynamoDB table. It refuses to run
// without DYNAMODB_ENDPOINT so it can never touch real AWS.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/pfsantosdasilva/cx-case-pipeline/internal/awsx"
	"github.com/pfsantosdasilva/cx-case-pipeline/internal/config"
	"github.com/pfsantosdasilva/cx-case-pipeline/internal/store/dynamo"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "localsetup:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	if cfg.DynamoDBEndpoint == "" {
		return errors.New("DYNAMODB_ENDPOINT is empty: refusing to run against real AWS")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	clients, err := awsx.NewClients(ctx, cfg)
	if err != nil {
		return err
	}
	if err := dynamo.EnsureTable(ctx, clients.DynamoDB, cfg.CasesTable); err != nil {
		return err
	}
	fmt.Println("table ready:", cfg.CasesTable)
	return nil
}
