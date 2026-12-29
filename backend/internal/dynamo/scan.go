// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

// Package dynamo reads today's EasyCLA tables. It only scans and describes; it never writes.
package dynamo

import (
	"context"
	"fmt"
	"os"
	"regexp"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// Item is one DynamoDB row.
type Item = map[string]types.AttributeValue

// Key is DynamoDB's LastEvaluatedKey, the resume point of a scan.
type Key = map[string]types.AttributeValue

var stageRe = regexp.MustCompile(`^[a-z]+$`)

// Reader scans the cla-<stage>-<table> tables of one stage.
type Reader struct {
	client *dynamodb.Client
	stage  string
}

// New builds a reader from the standard AWS environment (profile, SSO, role or keys)
// and EASYCLA_STAGE or the given stage. Nothing is read from files of this repository.
func New(ctx context.Context, stage string) (*Reader, error) {
	if stage == "" {
		stage = os.Getenv("EASYCLA_STAGE")
	}
	if !stageRe.MatchString(stage) {
		return nil, fmt.Errorf("stage must be a word like dev or prod, got %q", stage)
	}
	region := os.Getenv("EASYCLA_AWS_REGION")
	if region == "" {
		region = "us-east-1"
	}
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("aws configuration: %w", err)
	}
	return &Reader{client: dynamodb.NewFromConfig(cfg), stage: stage}, nil
}

// TableName is the full name of a source table.
func (r *Reader) TableName(short string) string { return "cla-" + r.stage + "-" + short }

// Describe checks that a table exists and returns its approximate item count.
func (r *Reader) Describe(ctx context.Context, short string) (int64, error) {
	out, err := r.client.DescribeTable(ctx, &dynamodb.DescribeTableInput{TableName: aws.String(r.TableName(short))})
	if err != nil {
		return 0, fmt.Errorf("describe %s: %w", r.TableName(short), err)
	}
	return aws.ToInt64(out.Table.ItemCount), nil
}

// Page is one page of a scan.
type Page struct {
	Items   []Item
	LastKey Key // nil on the last page
}

// Scan reads the table page by page from start (nil = the beginning) and hands every page
// to fn with the key to continue from. It stops when fn returns an error or the table ends.
func (r *Reader) Scan(ctx context.Context, short string, start Key, fn func(Page) error) error {
	input := &dynamodb.ScanInput{TableName: aws.String(r.TableName(short)), ExclusiveStartKey: start}
	for {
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
		input.ExclusiveStartKey = page.LastKey
	}
}
