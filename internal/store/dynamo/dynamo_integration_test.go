//go:build integration

package dynamo

import (
	"context"
	"crypto/rand"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/awsx"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases/casestest"
	"github.com/PaulinhoEletron/cx-case-pipeline/internal/config"
)

// Requires `docker compose up -d --wait` (DynamoDB Local on :8000).
func client(t *testing.T) *dynamodb.Client {
	t.Helper()
	t.Setenv("AWS_ACCESS_KEY_ID", "local")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "local")
	cl, err := awsx.NewClients(context.Background(), config.Config{Region: "us-east-1", DynamoDBEndpoint: "http://localhost:8000"})
	if err != nil {
		t.Fatal(err)
	}
	return cl.DynamoDB
}

func tempTable(t *testing.T, db *dynamodb.Client) string {
	t.Helper()
	name := fmt.Sprintf("test-%d", time.Now().UnixNano())
	ctx := context.Background()
	if err := EnsureTable(ctx, db, name); err != nil {
		t.Fatal(err)
	}
	if err := EnsureTable(ctx, db, name); err != nil { // idempotent
		t.Fatalf("second EnsureTable: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.DeleteTable(context.Background(), &dynamodb.DeleteTableInput{TableName: aws.String(name)})
	})
	return name
}

func TestRepositoryContract(t *testing.T) {
	db := client(t)
	casestest.RunRepositoryTests(t, func(t *testing.T) cases.Repository {
		return New(db, tempTable(t, db))
	})
}

func TestExpiresAtStored(t *testing.T) {
	db := client(t)
	table := tempTable(t, db)
	repo := New(db, table)
	c, err := cases.New(cases.NewInput{Source: cases.SourceForm, Subject: "s", Body: "b"}, time.Now, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Create(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	out, err := db.GetItem(context.Background(), &dynamodb.GetItemInput{
		TableName: aws.String(table), Key: strKey(c.ID, skMeta),
	})
	if err != nil {
		t.Fatal(err)
	}
	n, ok := out.Item["expires_at"].(*types.AttributeValueMemberN)
	if !ok {
		t.Fatalf("expires_at = %v", out.Item["expires_at"])
	}
	if want := c.CreatedAt.Add(24 * time.Hour).Unix(); n.Value != strconv.FormatInt(want, 10) {
		t.Fatalf("expires_at = %s, want %d", n.Value, want)
	}
}

func TestEnsureTableAddsGSIToExistingTable(t *testing.T) {
	db := client(t)
	ctx := context.Background()
	name := fmt.Sprintf("test-legacy-%d", time.Now().UnixNano())
	legacy := CreateTableInput(name)
	legacy.GlobalSecondaryIndexes = nil
	legacy.AttributeDefinitions = legacy.AttributeDefinitions[:2]
	if _, err := db.CreateTable(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.DeleteTable(context.Background(), &dynamodb.DeleteTableInput{TableName: aws.String(name)})
	})
	if err := EnsureTable(ctx, db, name); err != nil {
		t.Fatal(err)
	}
	desc, err := db.DescribeTable(ctx, &dynamodb.DescribeTableInput{TableName: aws.String(name)})
	if err != nil {
		t.Fatal(err)
	}
	if len(desc.Table.GlobalSecondaryIndexes) != 1 || aws.ToString(desc.Table.GlobalSecondaryIndexes[0].IndexName) != "GSI1" {
		t.Fatalf("indexes = %+v", desc.Table.GlobalSecondaryIndexes)
	}
}
