package dynamo

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/agentauth"
)

// Sessions is an agentauth.Store on DynamoDB. Each session is one item:
// PK = "SESSION#<id>", SK = "META", expires_at = the session expiry (TTL
// removes it; Exists also checks it because TTL deletion is lazy).
type Sessions struct {
	api   API
	table string
}

var _ agentauth.Store = (*Sessions)(nil)

// NewSessions returns a session store on table.
func NewSessions(api API, table string) *Sessions {
	return &Sessions{api: api, table: table}
}

func sessionKey(id string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{
		"PK": &types.AttributeValueMemberS{Value: "SESSION#" + id},
		"SK": &types.AttributeValueMemberS{Value: "META"},
	}
}

// Put implements agentauth.Store.
func (s *Sessions) Put(ctx context.Context, id string, exp time.Time) error {
	item := sessionKey(id)
	item["expires_at"] = &types.AttributeValueMemberN{Value: strconv.FormatInt(exp.Unix(), 10)}
	if _, err := s.api.PutItem(ctx, &dynamodb.PutItemInput{TableName: aws.String(s.table), Item: item}); err != nil {
		return fmt.Errorf("dynamodb put session: %w", err)
	}
	return nil
}

// Exists implements agentauth.Store with one GetItem.
func (s *Sessions) Exists(ctx context.Context, id string, now time.Time) (bool, error) {
	out, err := s.api.GetItem(ctx, &dynamodb.GetItemInput{TableName: aws.String(s.table), Key: sessionKey(id)})
	if err != nil {
		return false, fmt.Errorf("dynamodb get session: %w", err)
	}
	if out.Item == nil {
		return false, nil
	}
	n, ok := out.Item["expires_at"].(*types.AttributeValueMemberN)
	if !ok {
		return false, nil
	}
	exp, err := strconv.ParseInt(n.Value, 10, 64)
	if err != nil {
		return false, nil
	}
	return now.Before(time.Unix(exp, 0)), nil
}

// Delete implements agentauth.Store.
func (s *Sessions) Delete(ctx context.Context, id string) error {
	if _, err := s.api.DeleteItem(ctx, &dynamodb.DeleteItemInput{TableName: aws.String(s.table), Key: sessionKey(id)}); err != nil {
		return fmt.Errorf("dynamodb delete session: %w", err)
	}
	return nil
}
