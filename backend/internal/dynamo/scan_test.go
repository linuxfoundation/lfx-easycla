// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package dynamo

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

func TestReadOnlyViaAssumedRole(t *testing.T) {
	const role = "arn:aws:iam::123456789012:role/lfx-easycla-import-reader"
	var assumes, scans atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Amz-Target") == "" {
			assumes.Add(1)
			if r.FormValue("Action") != "AssumeRole" || r.FormValue("RoleArn") != role || !strings.Contains(r.Header.Get("Authorization"), "Credential=source/") {
				t.Error("unexpected STS request")
			}
			w.Header().Set("Content-Type", "text/xml")
			_, _ = fmt.Fprint(w, `<AssumeRoleResponse><AssumeRoleResult><Credentials><AccessKeyId>reader</AccessKeyId><SecretAccessKey>example</SecretAccessKey><SessionToken>temporary</SessionToken><Expiration>2099-12-31T23:59:59Z</Expiration></Credentials></AssumeRoleResult></AssumeRoleResponse>`)
			return
		}
		var q struct {
			TableName, ProjectionExpression, ReturnConsumedCapacity string
			ConsistentRead                                          bool
			Limit                                                   int32
			ExpressionAttributeNames                                map[string]string
			ExclusiveStartKey                                       map[string]map[string]string
		}
		if json.NewDecoder(r.Body).Decode(&q) != nil || q.TableName != "cla-dev-events" || !strings.Contains(r.Header.Get("Authorization"), "Credential=reader/") || r.Header.Get("X-Amz-Security-Token") != "temporary" {
			t.Error("unexpected DynamoDB target or credentials")
		}
		w.Header().Set("Content-Type", "application/x-amz-json-1.0")
		switch r.Header.Get("X-Amz-Target") {
		case "DynamoDB_20120810.DescribeTable":
			_, _ = fmt.Fprint(w, `{"Table":{"ItemCount":2}}`)
		case "DynamoDB_20120810.Scan":
			if !q.ConsistentRead || q.ReturnConsumedCapacity != "TOTAL" || q.Limit != 1000 {
				t.Error("scan must be consistent and budget capacity per page")
			}
			if q.ProjectionExpression != "#f0,#f1" || q.ExpressionAttributeNames["#f0"] != "event_id" || q.ExpressionAttributeNames["#f1"] != "status" {
				t.Error("wrong projection")
			}
			switch scans.Add(1) {
			case 1:
				if q.ExclusiveStartKey["event_id"]["S"] != "previous" {
					t.Error("missing start key")
				}
				_, _ = fmt.Fprint(w, `{"Items":[],"LastEvaluatedKey":{"event_id":{"N":"9007199254740993"}}}`)
			case 2:
				if q.ExclusiveStartKey["event_id"]["N"] != "9007199254740993" {
					t.Error("incorrect continuation key")
				}
				_, _ = fmt.Fprint(w, `{"Items":[{"event_id":{"S":"id"}}],"LastEvaluatedKey":{}}`)
			default:
				t.Error("too many scans")
			}
		default:
			t.Error("unexpected AWS operation")
		}
	}))
	defer server.Close()
	t.Setenv("EASYCLA_IMPORT_ROLE_ARN", role)
	t.Setenv("AWS_ACCESS_KEY_ID", "source")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "example")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("EASYCLA_IMPORT_ON_DEMAND_RCU", "")
	t.Setenv("AWS_CONFIG_FILE", "/dev/null")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/dev/null")
	t.Setenv("AWS_ENDPOINT_URL_STS", server.URL)
	t.Setenv("AWS_ENDPOINT_URL_DYNAMODB", server.URL)
	ctx := t.Context()
	r, err := New(ctx, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if count, err := r.Describe(ctx, "events"); err != nil || count != 2 {
		t.Fatalf("count=%d error=%v", count, err)
	}
	var pages []Page
	err = r.Scan(ctx, "events", Key{"event_id": &types.AttributeValueMemberS{Value: "previous"}}, []string{"event_id", "status"}, func(p Page) error { pages = append(pages, p); return nil })
	if err != nil || assumes.Load() != 1 || len(pages) != 2 || pages[0].LastKey == nil || pages[1].LastKey != nil || len(pages[1].Items) != 1 {
		t.Fatalf("pages=%v assumes=%d error=%v", pages, assumes.Load(), err)
	}
}

func TestReaderRejectsInvalidSource(t *testing.T) {
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("EASYCLA_IMPORT_ON_DEMAND_RCU", "")
	t.Setenv("KUBERNETES_SERVICE_HOST", "example")
	for _, role := range []string{"", "arn:aws:iam::123456789012:role/unrelated"} {
		t.Setenv("EASYCLA_IMPORT_ROLE_ARN", role)
		if _, err := New(t.Context(), "dev"); err == nil {
			t.Error("expected role error")
		}
	}
	if _, err := New(t.Context(), "staging"); err == nil {
		t.Error("invalid stage accepted")
	}
}

// A response can stall even after HTTP 200. Only a complete page can advance
// the checkpoint, and a retried request must start with the same key.
func TestStalledScanResponse(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ ExclusiveStartKey map[string]map[string]string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ExclusiveStartKey["event_id"]["S"] != "previous" {
			t.Error("scan did not use the committed key")
		}
		w.Header().Set("Content-Type", "application/x-amz-json-1.0")
		if attempts.Add(1) == 1 {
			_, _ = fmt.Fprint(w, `{"Items":[`)
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
				t.Error("stalled response never cancelled")
			}
			return
		}
		_, _ = fmt.Fprint(w, `{"Items":[{"event_id":{"S":"complete"}}]}`)
	}))
	defer server.Close()
	t.Setenv("EASYCLA_IMPORT_ROLE_ARN", "")
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "example")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("EASYCLA_IMPORT_ON_DEMAND_RCU", "")
	t.Setenv("AWS_CONFIG_FILE", "/dev/null")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/dev/null")
	t.Setenv("AWS_ENDPOINT_URL_DYNAMODB", server.URL)
	t.Setenv("AWS_MAX_ATTEMPTS", "2")
	r, err := newReader(t.Context(), "dev", 250*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	r.budgets["events"] = readBudget{units: 256, pageSize: 1000}
	pages := 0
	err = r.Scan(t.Context(), "events", Key{"event_id": &types.AttributeValueMemberS{Value: "previous"}}, nil, func(page Page) error {
		pages++
		if len(page.Items) != 1 || page.LastKey != nil {
			t.Error("partial scan result")
		}
		return nil
	})
	if err != nil || attempts.Load() != 2 || pages != 1 {
		t.Fatalf("attempts=%d pages=%d err=%v", attempts.Load(), pages, err)
	}
}

func TestReadBudgets(t *testing.T) {
	table := &types.TableDescription{ItemCount: aws.Int64(1000), TableSizeBytes: aws.Int64(1024 * 1000)}
	check := func(requested int, want readBudget) {
		t.Helper()
		if got := budgetFor(table, requested); got != want {
			t.Fatalf("budget=%+v want %+v", got, want)
		}
	}
	check(1024, readBudget{1024, 1000})
	table.WarmThroughput = &types.TableWarmThroughputDescription{ReadUnitsPerSecond: aws.Int64(200)}
	table.OnDemandThroughput = &types.OnDemandThroughput{MaxReadRequestUnits: aws.Int64(-1)}
	check(1024, readBudget{100, 400})
	table.OnDemandThroughput.MaxReadRequestUnits = aws.Int64(20)
	check(1024, readBudget{10, 40})
	table.ProvisionedThroughput = &types.ProvisionedThroughputDescription{ReadCapacityUnits: aws.Int64(5)}
	check(256, readBudget{2.5, 10})
	check(1024, readBudget{2.5, 10})
	for _, v := range []string{"0", "-1", "1025", "unlimited"} {
		t.Setenv("EASYCLA_IMPORT_ON_DEMAND_RCU", v)
		if _, err := New(t.Context(), "dev"); err == nil {
			t.Errorf("accepted %q", v)
		}
	}
}
