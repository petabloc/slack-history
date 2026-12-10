package security

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// Store remembers what has already been alerted so hourly runs, EventBridge
// retries and overlapping fetch windows never post the same CVE twice.
type Store interface {
	// Claim atomically records that cve is being alerted at `level`. ok is
	// false if it was already alerted at that level or higher. prev is the
	// previously stored level (LevelNone if the CVE is new).
	Claim(ctx context.Context, cve string, level Level) (ok bool, prev Level, err error)
	// Release undoes a successful Claim (used when the Slack post fails so the
	// next run retries): the stored level goes back to prev.
	Release(ctx context.Context, cve string, claimed, prev Level) error
	// Cursor returns the time of the last fully successful run.
	Cursor(ctx context.Context) (t time.Time, found bool, err error)
	SetCursor(ctx context.Context, t time.Time) error
}

// ---------------------------------------------------------------------------

// MemStore is an in-memory Store (tests, dry runs).
type MemStore struct {
	mu     sync.Mutex
	levels map[string]Level
	cursor time.Time
	has    bool
}

// NewMemStore creates an empty in-memory store.
func NewMemStore() *MemStore { return &MemStore{levels: map[string]Level{}} }

func (m *MemStore) Claim(_ context.Context, cve string, level Level) (bool, Level, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev := m.levels[cve]
	if prev >= level {
		return false, prev, nil
	}
	m.levels[cve] = level
	return true, prev, nil
}

func (m *MemStore) Release(_ context.Context, cve string, claimed, prev Level) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.levels[cve] != claimed {
		return nil
	}
	if prev == LevelNone {
		delete(m.levels, cve)
	} else {
		m.levels[cve] = prev
	}
	return nil
}

func (m *MemStore) Cursor(context.Context) (time.Time, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cursor, m.has, nil
}

func (m *MemStore) SetCursor(_ context.Context, t time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cursor, m.has = t, true
	return nil
}

// Level returns the stored level (tests).
func (m *MemStore) Level(cve string) Level {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.levels[cve]
}

// ---------------------------------------------------------------------------

// ddbAPI is the subset of the DynamoDB client DynamoStore uses.
type ddbAPI interface {
	UpdateItem(ctx context.Context, in *dynamodb.UpdateItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error)
	DeleteItem(ctx context.Context, in *dynamodb.DeleteItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error)
	GetItem(ctx context.Context, in *dynamodb.GetItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error)
	PutItem(ctx context.Context, in *dynamodb.PutItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error)
}

// DynamoStore keeps alert state in a DynamoDB table with a string hash key
// `pk` and a TTL attribute `ttl`. Items: "cve#<ID>" (level) and "cursor".
type DynamoStore struct {
	api   ddbAPI
	table string
	ttl   time.Duration
	now   func() time.Time
}

// NewDynamoStore connects to DynamoDB using the default AWS credential chain
// (the ECS task role in production).
func NewDynamoStore(ctx context.Context, table string) (*DynamoStore, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("aws config: %w", err)
	}
	return &DynamoStore{api: dynamodb.NewFromConfig(cfg), table: table, ttl: 60 * 24 * time.Hour, now: time.Now}, nil
}

func (d *DynamoStore) key(cve string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{"pk": &types.AttributeValueMemberS{Value: "cve#" + cve}}
}

func num(l Level) types.AttributeValue {
	return &types.AttributeValueMemberN{Value: strconv.Itoa(int(l))}
}

func (d *DynamoStore) Claim(ctx context.Context, cve string, level Level) (bool, Level, error) {
	out, err := d.api.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:           aws.String(d.table),
		Key:                 d.key(cve),
		UpdateExpression:    aws.String("SET #l = :new, #t = :ttl, #u = :u"),
		ConditionExpression: aws.String("attribute_not_exists(#l) OR #l < :new"),
		ExpressionAttributeNames: map[string]string{
			"#l": "level", "#t": "ttl", "#u": "updated",
		},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":new": num(level),
			":ttl": &types.AttributeValueMemberN{Value: strconv.FormatInt(d.now().Add(d.ttl).Unix(), 10)},
			":u":   &types.AttributeValueMemberS{Value: d.now().UTC().Format(time.RFC3339)},
		},
		ReturnValues: types.ReturnValueAllOld,
	})
	if err != nil {
		var ccf *types.ConditionalCheckFailedException
		if errors.As(err, &ccf) {
			return false, LevelNone, nil
		}
		return false, LevelNone, fmt.Errorf("dynamodb claim %s: %w", cve, err)
	}
	prev := LevelNone
	if v, ok := out.Attributes["level"].(*types.AttributeValueMemberN); ok {
		if n, err := strconv.Atoi(v.Value); err == nil {
			prev = Level(n)
		}
	}
	return true, prev, nil
}

func (d *DynamoStore) Release(ctx context.Context, cve string, claimed, prev Level) error {
	cond := aws.String("#l = :claimed")
	names := map[string]string{"#l": "level"}
	if prev == LevelNone {
		_, err := d.api.DeleteItem(ctx, &dynamodb.DeleteItemInput{
			TableName: aws.String(d.table), Key: d.key(cve),
			ConditionExpression:       cond,
			ExpressionAttributeNames:  names,
			ExpressionAttributeValues: map[string]types.AttributeValue{":claimed": num(claimed)},
		})
		return ignoreCondFail(err)
	}
	_, err := d.api.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName: aws.String(d.table), Key: d.key(cve),
		UpdateExpression:          aws.String("SET #l = :prev"),
		ConditionExpression:       cond,
		ExpressionAttributeNames:  names,
		ExpressionAttributeValues: map[string]types.AttributeValue{":claimed": num(claimed), ":prev": num(prev)},
	})
	return ignoreCondFail(err)
}

func ignoreCondFail(err error) error {
	var ccf *types.ConditionalCheckFailedException
	if err == nil || errors.As(err, &ccf) {
		return nil
	}
	return err
}

func (d *DynamoStore) Cursor(ctx context.Context) (time.Time, bool, error) {
	out, err := d.api.GetItem(ctx, &dynamodb.GetItemInput{
		TableName:      aws.String(d.table),
		Key:            map[string]types.AttributeValue{"pk": &types.AttributeValueMemberS{Value: "cursor"}},
		ConsistentRead: aws.Bool(true),
	})
	if err != nil {
		return time.Time{}, false, fmt.Errorf("dynamodb get cursor: %w", err)
	}
	v, ok := out.Item["value"].(*types.AttributeValueMemberS)
	if !ok {
		return time.Time{}, false, nil
	}
	t, err := time.Parse(time.RFC3339, v.Value)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("bad cursor %q: %w", v.Value, err)
	}
	return t, true, nil
}

func (d *DynamoStore) SetCursor(ctx context.Context, t time.Time) error {
	_, err := d.api.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String(d.table),
		Item: map[string]types.AttributeValue{
			"pk":    &types.AttributeValueMemberS{Value: "cursor"},
			"value": &types.AttributeValueMemberS{Value: t.UTC().Format(time.RFC3339)},
		},
	})
	if err != nil {
		return fmt.Errorf("dynamodb set cursor: %w", err)
	}
	return nil
}
