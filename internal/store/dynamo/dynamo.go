// Package dynamo is the DynamoDB adapter for cases.Repository (single table).
//
// Keys: PK = "CASE#<id>"; SK = "META" for the case, "HIST#<entryID>" for
// history, "OUTBOX#<detail-type>" for events waiting to be published.
// Every item carries expires_at (epoch seconds) for TTL.
package dynamo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/cases"
)

const (
	skMeta     = "META"
	skHistPref = "HIST#"
)

// API is the subset of *dynamodb.Client used by the adapter.
type API interface {
	GetItem(ctx context.Context, in *dynamodb.GetItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error)
	PutItem(ctx context.Context, in *dynamodb.PutItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error)
	UpdateItem(ctx context.Context, in *dynamodb.UpdateItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error)
	DeleteItem(ctx context.Context, in *dynamodb.DeleteItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error)
	Query(ctx context.Context, in *dynamodb.QueryInput, opts ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error)
}

// Repo implements cases.Repository on DynamoDB.
type Repo struct {
	api   API
	table string
}

var _ cases.Repository = (*Repo)(nil)

// New returns a repository using the given table.
func New(api API, table string) *Repo { return &Repo{api: api, table: table} }

type caseItem struct {
	PK            string    `dynamodbav:"PK"`
	SK            string    `dynamodbav:"SK"`
	ID            string    `dynamodbav:"id"`
	Source        string    `dynamodbav:"source"`
	Subject       string    `dynamodbav:"subject"`
	Body          string    `dynamodbav:"body"`
	CustomerEmail string    `dynamodbav:"customer_email,omitempty"`
	ExternalRef   string    `dynamodbav:"external_ref,omitempty"`
	Status        string    `dynamodbav:"status"`
	Category      string    `dynamodbav:"category,omitempty"`
	CreatedAt     time.Time `dynamodbav:"created_at"`
	UpdatedAt     time.Time `dynamodbav:"updated_at"`
	Version       int       `dynamodbav:"version"`
	ExpiresAt     int64     `dynamodbav:"expires_at"`
	// Sparse GSI1 keys: only items that carry both appear in the index.
	GSI1PK string `dynamodbav:"GSI1PK,omitempty"`
	GSI1SK string `dynamodbav:"GSI1SK,omitempty"`
}

type histItem struct {
	PK        string            `dynamodbav:"PK"`
	SK        string            `dynamodbav:"SK"`
	CaseID    string            `dynamodbav:"case_id"`
	ID        string            `dynamodbav:"id"`
	At        time.Time         `dynamodbav:"at"`
	Kind      string            `dynamodbav:"kind"`
	Actor     string            `dynamodbav:"actor"`
	Data      map[string]string `dynamodbav:"data,omitempty"`
	ExpiresAt int64             `dynamodbav:"expires_at"`
}

func pk(id string) string { return "CASE#" + id }

// GSI1 is the generic sparse index (GSI1PK hash, GSI1SK range). Case META
// items use it for "cases by status, newest first".
const gsi1 = "GSI1"

func statusGSI1PK(s cases.Status) string { return "STATUS#" + string(s) }

func gsi1SK(createdAt time.Time, id string) string {
	return createdAt.UTC().Format(time.RFC3339Nano) + "#" + id
}

func (it caseItem) toCase() cases.Case {
	created := it.CreatedAt.UTC()
	return cases.Case{
		ID: it.ID, Source: cases.Source(it.Source), Subject: it.Subject, Body: it.Body,
		CustomerEmail: it.CustomerEmail, ExternalRef: it.ExternalRef,
		Status: cases.Status(it.Status), Category: it.Category,
		CreatedAt: created, UpdatedAt: it.UpdatedAt.UTC(), Version: it.Version,
		ExpiresAt: created.Add(cases.TTL),
	}
}

func strKey(id, sk string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{
		"PK": &types.AttributeValueMemberS{Value: pk(id)},
		"SK": &types.AttributeValueMemberS{Value: sk},
	}
}

func isConditionFailed(err error) bool {
	var ccf *types.ConditionalCheckFailedException
	return errors.As(err, &ccf)
}

// Create implements cases.Repository.
func (r *Repo) Create(ctx context.Context, c cases.Case) error {
	if err := c.Validate(); err != nil {
		return err
	}
	item, err := attributevalue.MarshalMap(caseItem{
		PK: pk(c.ID), SK: skMeta, ID: c.ID, Source: string(c.Source), Subject: c.Subject, Body: c.Body,
		CustomerEmail: c.CustomerEmail, ExternalRef: c.ExternalRef, Status: string(c.Status),
		Category: c.Category, CreatedAt: c.CreatedAt.UTC(), UpdatedAt: c.UpdatedAt.UTC(),
		Version: c.Version, ExpiresAt: c.CreatedAt.Add(cases.TTL).Unix(),
		GSI1PK: statusGSI1PK(c.Status), GSI1SK: gsi1SK(c.CreatedAt, c.ID),
	})
	if err != nil {
		return fmt.Errorf("marshal case: %w", err)
	}
	return r.put(ctx, item)
}

func (r *Repo) put(ctx context.Context, item map[string]types.AttributeValue) error {
	_, err := r.api.PutItem(ctx, &dynamodb.PutItemInput{
		TableName:           aws.String(r.table),
		Item:                item,
		ConditionExpression: aws.String("attribute_not_exists(PK)"),
	})
	if isConditionFailed(err) {
		return cases.ErrAlreadyExists
	}
	if err != nil {
		return fmt.Errorf("dynamodb put item: %w", err)
	}
	return nil
}

// Get implements cases.Repository.
func (r *Repo) Get(ctx context.Context, id string) (cases.Case, error) {
	out, err := r.api.GetItem(ctx, &dynamodb.GetItemInput{
		TableName:      aws.String(r.table),
		Key:            strKey(id, skMeta),
		ConsistentRead: aws.Bool(true),
	})
	if err != nil {
		return cases.Case{}, fmt.Errorf("dynamodb get item: %w", err)
	}
	if out.Item == nil {
		return cases.Case{}, cases.ErrNotFound
	}
	var it caseItem
	if err := attributevalue.UnmarshalMap(out.Item, &it); err != nil {
		return cases.Case{}, fmt.Errorf("unmarshal case: %w", err)
	}
	return it.toCase(), nil
}

// UpdateStatus implements cases.Repository.
func (r *Repo) UpdateStatus(ctx context.Context, id string, expectedVersion int, to cases.Status, at time.Time) (cases.Case, error) {
	return r.update(ctx, id, expectedVersion, to, nil, at)
}

// Classify implements cases.Repository.
func (r *Repo) Classify(ctx context.Context, id string, expectedVersion int, category string, at time.Time) (cases.Case, error) {
	return r.update(ctx, id, expectedVersion, cases.StatusClassified, &category, at)
}

// update checks version and transition, then writes the new status (and the
// category when given) under a version condition.
func (r *Repo) update(ctx context.Context, id string, expectedVersion int, to cases.Status, category *string, at time.Time) (cases.Case, error) {
	cur, err := r.Get(ctx, id)
	if err != nil {
		return cases.Case{}, err
	}
	if cur.Version != expectedVersion {
		return cases.Case{}, cases.ErrConflict
	}
	if !cases.CanTransition(cur.Status, to) {
		return cases.Case{}, cases.ErrInvalidTransition
	}
	expr := "SET #s = :to, updated_at = :at, #v = :next, GSI1PK = :gsi1pk, GSI1SK = :gsi1sk"
	values := map[string]types.AttributeValue{
		":expected": &types.AttributeValueMemberN{Value: fmt.Sprint(expectedVersion)},
		":next":     &types.AttributeValueMemberN{Value: fmt.Sprint(expectedVersion + 1)},
		":from":     &types.AttributeValueMemberS{Value: string(cur.Status)},
		":to":       &types.AttributeValueMemberS{Value: string(to)},
		":at":       &types.AttributeValueMemberS{Value: at.UTC().Format(time.RFC3339Nano)},
		":gsi1pk":   &types.AttributeValueMemberS{Value: statusGSI1PK(to)},
		":gsi1sk":   &types.AttributeValueMemberS{Value: gsi1SK(cur.CreatedAt, id)},
	}
	if category != nil {
		expr += ", category = :cat"
		values[":cat"] = &types.AttributeValueMemberS{Value: *category}
	}
	out, err := r.api.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:           aws.String(r.table),
		Key:                 strKey(id, skMeta),
		ConditionExpression: aws.String("#v = :expected AND #s = :from"),
		UpdateExpression:    aws.String(expr),
		ExpressionAttributeNames: map[string]string{
			"#s": "status", "#v": "version",
		},
		ExpressionAttributeValues: values,
		ReturnValues:              types.ReturnValueAllNew,
	})
	if isConditionFailed(err) {
		return cases.Case{}, cases.ErrConflict
	}
	if err != nil {
		return cases.Case{}, fmt.Errorf("dynamodb update item: %w", err)
	}
	var it caseItem
	if err := attributevalue.UnmarshalMap(out.Attributes, &it); err != nil {
		return cases.Case{}, fmt.Errorf("unmarshal case: %w", err)
	}
	return it.toCase(), nil
}

// AppendHistory implements cases.Repository.
func (r *Repo) AppendHistory(ctx context.Context, e cases.HistoryEntry) error {
	if err := e.Validate(); err != nil {
		return err
	}
	item, err := attributevalue.MarshalMap(histItem{
		PK: pk(e.CaseID), SK: skHistPref + e.ID, CaseID: e.CaseID, ID: e.ID, At: e.At.UTC(),
		Kind: e.Kind, Actor: e.Actor, Data: e.Data, ExpiresAt: e.At.Add(cases.TTL).Unix(),
	})
	if err != nil {
		return fmt.Errorf("marshal history: %w", err)
	}
	return r.put(ctx, item)
}

// ListHistory implements cases.Repository.
func (r *Repo) ListHistory(ctx context.Context, caseID string) ([]cases.HistoryEntry, error) {
	pager := dynamodb.NewQueryPaginator(r.api, &dynamodb.QueryInput{
		TableName:              aws.String(r.table),
		KeyConditionExpression: aws.String("PK = :pk AND begins_with(SK, :sk)"),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":pk": &types.AttributeValueMemberS{Value: pk(caseID)},
			":sk": &types.AttributeValueMemberS{Value: skHistPref},
		},
		ConsistentRead: aws.Bool(true),
	})
	out := []cases.HistoryEntry{}
	for pager.HasMorePages() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("dynamodb query history: %w", err)
		}
		var items []histItem
		if err := attributevalue.UnmarshalListOfMaps(page.Items, &items); err != nil {
			return nil, fmt.Errorf("unmarshal history: %w", err)
		}
		for _, it := range items {
			out = append(out, cases.HistoryEntry{
				CaseID: it.CaseID, ID: it.ID, At: it.At.UTC(), Kind: it.Kind, Actor: it.Actor, Data: it.Data,
			})
		}
	}
	return out, nil
}

// List implements cases.Repository. It queries GSI1 (newest first by creation
// time): one query for a status, or one per known status merged for nil.
func (r *Repo) List(ctx context.Context, status *cases.Status, limit int) ([]cases.Case, error) {
	if limit <= 0 {
		return []cases.Case{}, nil
	}
	statuses := cases.AllStatuses()
	if status != nil {
		statuses = []cases.Status{*status}
	}
	out := []cases.Case{}
	for _, st := range statuses {
		got, err := r.queryStatus(ctx, st, limit)
		if err != nil {
			return nil, err
		}
		out = append(out, got...)
	}
	cases.SortNewestFirst(out)
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// queryStatus returns up to limit cases in one status, newest first.
func (r *Repo) queryStatus(ctx context.Context, st cases.Status, limit int) ([]cases.Case, error) {
	pager := dynamodb.NewQueryPaginator(r.api, &dynamodb.QueryInput{
		TableName:              aws.String(r.table),
		IndexName:              aws.String(gsi1),
		KeyConditionExpression: aws.String("GSI1PK = :pk"),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":pk": &types.AttributeValueMemberS{Value: statusGSI1PK(st)},
		},
		ScanIndexForward: aws.Bool(false),
		Limit:            aws.Int32(int32(limit)), //nolint:gosec // limit is small and capped by the API
	}, func(o *dynamodb.QueryPaginatorOptions) { o.Limit = int32(limit) }) //nolint:gosec
	out := []cases.Case{}
	for pager.HasMorePages() && len(out) < limit {
		res, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("dynamodb query cases by status: %w", err)
		}
		var items []caseItem
		if err := attributevalue.UnmarshalListOfMaps(res.Items, &items); err != nil {
			return nil, fmt.Errorf("unmarshal cases: %w", err)
		}
		for _, it := range items {
			out = append(out, it.toCase())
		}
	}
	return out, nil
}
