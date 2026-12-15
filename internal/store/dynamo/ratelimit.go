package dynamo

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/pfsantosdasilva/cx-case-pipeline/internal/ratelimit"
)

// Limiter is a fixed-window ratelimit.Limiter on DynamoDB. Each window is one
// item: PK = "RATE#<key>", SK = "<window start, epoch seconds>", with
// expires_at set to the window end so TTL removes it.
type Limiter struct {
	api    API
	table  string
	limit  int
	window time.Duration
	now    func() time.Time
}

var _ ratelimit.Limiter = (*Limiter)(nil)

// NewLimiter allows limit hits per window per key.
func NewLimiter(api API, table string, limit int, window time.Duration) *Limiter {
	return &Limiter{api: api, table: table, limit: limit, window: window, now: time.Now}
}

// Allow implements ratelimit.Limiter. The increment is atomic and conditional
// on the count being below the limit, so concurrent callers never exceed it.
func (l *Limiter) Allow(ctx context.Context, key string) (bool, time.Duration, error) {
	t := l.now()
	start := t.Truncate(l.window)
	end := start.Add(l.window)
	_, err := l.api.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName: aws.String(l.table),
		Key: map[string]types.AttributeValue{
			"PK": &types.AttributeValueMemberS{Value: "RATE#" + key},
			"SK": &types.AttributeValueMemberS{Value: strconv.FormatInt(start.Unix(), 10)},
		},
		UpdateExpression:         aws.String("ADD #c :one SET expires_at = :exp"),
		ConditionExpression:      aws.String("attribute_not_exists(#c) OR #c < :max"),
		ExpressionAttributeNames: map[string]string{"#c": "count"},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":one": &types.AttributeValueMemberN{Value: "1"},
			":max": &types.AttributeValueMemberN{Value: strconv.Itoa(l.limit)},
			":exp": &types.AttributeValueMemberN{Value: strconv.FormatInt(end.Unix(), 10)},
		},
	})
	if isConditionFailed(err) {
		return false, end.Sub(t), nil
	}
	if err != nil {
		return false, 0, fmt.Errorf("dynamodb rate limit: %w", err)
	}
	return true, 0, nil
}
