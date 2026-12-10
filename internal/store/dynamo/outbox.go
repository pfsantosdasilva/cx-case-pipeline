package dynamo

import (
	"context"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/bus"
)

const skOutboxPref = "OUTBOX#"

var _ bus.Outbox = (*Repo)(nil)

// PutOutbox implements bus.Outbox. Items are keyed by detail type, and an
// existing item is left untouched (conditional put).
func (r *Repo) PutOutbox(ctx context.Context, p bus.Pending, expiresAt time.Time) error {
	_, err := r.api.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String(r.table),
		Item: map[string]types.AttributeValue{
			"PK":          &types.AttributeValueMemberS{Value: pk(p.CaseID)},
			"SK":          &types.AttributeValueMemberS{Value: skOutboxPref + p.DetailType},
			"case_id":     &types.AttributeValueMemberS{Value: p.CaseID},
			"detail_type": &types.AttributeValueMemberS{Value: p.DetailType},
			"detail":      &types.AttributeValueMemberS{Value: string(p.Detail)},
			"expires_at":  &types.AttributeValueMemberN{Value: fmt.Sprint(expiresAt.Unix())},
		},
		ConditionExpression: aws.String("attribute_not_exists(PK)"),
	})
	if isConditionFailed(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("dynamodb put outbox: %w", err)
	}
	return nil
}

// ListOutbox implements bus.Outbox.
func (r *Repo) ListOutbox(ctx context.Context, caseID string) ([]bus.Pending, error) {
	pager := dynamodb.NewQueryPaginator(r.api, &dynamodb.QueryInput{
		TableName:              aws.String(r.table),
		KeyConditionExpression: aws.String("PK = :pk AND begins_with(SK, :sk)"),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":pk": &types.AttributeValueMemberS{Value: pk(caseID)},
			":sk": &types.AttributeValueMemberS{Value: skOutboxPref},
		},
		ConsistentRead: aws.Bool(true),
	})
	out := []bus.Pending{}
	for pager.HasMorePages() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("dynamodb query outbox: %w", err)
		}
		for _, it := range page.Items {
			dt, _ := it["detail_type"].(*types.AttributeValueMemberS)
			d, _ := it["detail"].(*types.AttributeValueMemberS)
			if dt == nil || d == nil {
				continue
			}
			out = append(out, bus.Pending{CaseID: caseID, DetailType: dt.Value, Detail: []byte(d.Value)})
		}
	}
	return out, nil
}

// DeleteOutbox implements bus.Outbox. Deleting a missing item is not an error.
func (r *Repo) DeleteOutbox(ctx context.Context, caseID, detailType string) error {
	if _, err := r.api.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: aws.String(r.table),
		Key:       strKey(caseID, skOutboxPref+detailType),
	}); err != nil {
		return fmt.Errorf("dynamodb delete outbox: %w", err)
	}
	return nil
}
