// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

// Package dynamo reads today's EasyCLA tables. It only scans and describes; it never writes.
package dynamo

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/diagnostic"
)

// Item is one DynamoDB row.
type Item = map[string]types.AttributeValue

// Key is DynamoDB's LastEvaluatedKey, the resume point of a scan.
type Key = map[string]types.AttributeValue

var readerRole = regexp.MustCompile(`^arn:aws:iam::[0-9]{12}:role/lfx-easycla-import-reader$`)

// Reader scans the cla-<stage>-<table> tables of one stage.
type Reader struct {
	client      *dynamodb.Client
	stage       string
	budgets     map[string]readBudget
	onDemandRCU int
}

type readBudget struct {
	units    float64
	pageSize int32
}

// New builds a reader from the standard AWS environment (profile, SSO, role or keys)
// and EASYCLA_STAGE or the given stage. Nothing is read from files of this repository.
func New(ctx context.Context, stage string) (*Reader, error) {
	return newReader(ctx, stage, 45*time.Second)
}

func newReader(ctx context.Context, stage string, timeout time.Duration) (*Reader, error) {
	if stage == "" {
		stage = os.Getenv("EASYCLA_STAGE")
	}
	if stage != "dev" && stage != "prod" {
		return nil, fmt.Errorf("stage must be dev or prod, got %q", stage)
	}
	onDemandRCU := 256
	if raw := os.Getenv("EASYCLA_IMPORT_ON_DEMAND_RCU"); raw != "" {
		var err error
		onDemandRCU, err = strconv.Atoi(raw)
		if err != nil || onDemandRCU < 1 || onDemandRCU > 1024 {
			return nil, diagnostic.Message("EASYCLA_IMPORT_ON_DEMAND_RCU must be between 1 and 1024")
		}
	}
	region := os.Getenv("EASYCLA_AWS_REGION")
	if region == "" {
		region = "us-east-1"
	}
	// Bound each HTTP attempt, including a stalled response body. A timeout
	// must leave the previous checkpoint intact and release the import lock.
	client := awshttp.NewBuildableClient().WithTimeout(timeout)
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region), config.WithHTTPClient(client))
	if err != nil {
		return nil, fmt.Errorf("aws configuration: %w", err)
	}
	// IRSA supplies the platform role. Only the DynamoDB client uses the source role.
	if role := os.Getenv("EASYCLA_IMPORT_ROLE_ARN"); role != "" {
		if !readerRole.MatchString(role) {
			return nil, diagnostic.Message("invalid EASYCLA_IMPORT_ROLE_ARN")
		}
		cfg.Credentials = aws.NewCredentialsCache(stscreds.NewAssumeRoleProvider(sts.NewFromConfig(cfg), role, func(o *stscreds.AssumeRoleOptions) {
			o.RoleSessionName = "easycla-import-" + stage
		}))
	} else if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		return nil, diagnostic.Message("EASYCLA_IMPORT_ROLE_ARN is required in Kubernetes")
	}
	return &Reader{client: dynamodb.NewFromConfig(cfg), stage: stage, budgets: map[string]readBudget{}, onDemandRCU: onDemandRCU}, nil
}

// TableName is the full name of a source table.
func (r *Reader) TableName(short string) string { return "cla-" + r.stage + "-" + short }

// Describe checks that a table exists and returns its approximate item count.
func (r *Reader) Describe(ctx context.Context, short string) (int64, error) {
	out, err := r.client.DescribeTable(ctx, &dynamodb.DescribeTableInput{TableName: aws.String(r.TableName(short))})
	if err != nil {
		return 0, fmt.Errorf("describe %s: %w", r.TableName(short), err)
	}
	if out.Table == nil {
		return 0, fmt.Errorf("describe %s: missing table", r.TableName(short))
	}
	r.budgets[short] = budgetFor(out.Table, r.onDemandRCU)
	return aws.ToInt64(out.Table.ItemCount), nil
}

// Keep headroom on provisioned tables and respect any smaller table-specific
// limits. Changing the on-demand setting never raises a provisioned budget.
func budgetFor(table *types.TableDescription, onDemand int) readBudget {
	units := float64(onDemand)
	if p := table.ProvisionedThroughput; p != nil && aws.ToInt64(p.ReadCapacityUnits) > 0 {
		units = min(256, float64(*p.ReadCapacityUnits)/2)
	} else {
		if d := table.OnDemandThroughput; d != nil && aws.ToInt64(d.MaxReadRequestUnits) > 0 {
			units = min(units, float64(*d.MaxReadRequestUnits)/2)
		}
		if w := table.WarmThroughput; w != nil && aws.ToInt64(w.ReadUnitsPerSecond) > 0 {
			units = min(units, float64(*w.ReadUnitsPerSecond)/2)
		}
	}
	avg := max(int64(1), aws.ToInt64(table.TableSizeBytes)/max(aws.ToInt64(table.ItemCount), 1))
	pageSize := int32(min(int64(1000), max(1, int64(4096*units)/avg)))
	return readBudget{units: units, pageSize: pageSize}
}

// Page is one page of a scan.
type Page struct {
	Items   []Item
	LastKey Key // nil on the last page
}

// Scan reads the table page by page from start (nil = the beginning) and hands every page
// to fn with the key to continue from. It stops when fn returns an error or the table ends.
func (r *Reader) Scan(ctx context.Context, short string, start Key, fields []string, fn func(Page) error) error {
	if _, ok := r.budgets[short]; !ok {
		if _, err := r.Describe(ctx, short); err != nil {
			return err
		}
	}
	budget := r.budgets[short]
	input := &dynamodb.ScanInput{TableName: aws.String(r.TableName(short)), ExclusiveStartKey: start, ConsistentRead: aws.Bool(true),
		Limit: aws.Int32(budget.pageSize), ReturnConsumedCapacity: types.ReturnConsumedCapacityTotal}
	if len(fields) > 0 {
		names := make([]string, len(fields))
		input.ExpressionAttributeNames = make(map[string]string, len(fields))
		for i, field := range fields {
			names[i] = fmt.Sprintf("#f%d", i)
			input.ExpressionAttributeNames[names[i]] = field
		}
		input.ProjectionExpression = aws.String(strings.Join(names, ","))
	}
	for {
		started := time.Now()
		out, err := r.client.Scan(ctx, input)
		if err != nil {
			return fmt.Errorf("scan %s: %w", r.TableName(short), err)
		}
		page := Page{Items: out.Items}
		if len(out.LastEvaluatedKey) > 0 {
			page.LastKey = out.LastEvaluatedKey
		}
		if err := fn(page); err != nil {
			return err
		}
		if page.LastKey == nil {
			return nil
		}
		// Include time already spent on the request, conversion and database writes.
		if cost := out.ConsumedCapacity; cost != nil {
			delay := time.Duration(aws.ToFloat64(cost.CapacityUnits)/budget.units*float64(time.Second)) - time.Since(started)
			if delay > 0 {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(delay):
				}
			}
		}
		input.ExclusiveStartKey = page.LastKey
	}
}
