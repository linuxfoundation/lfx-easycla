// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
)

func s(v string) *types.AttributeValueMemberS { return &types.AttributeValueMemberS{Value: v} }
func n(v string) *types.AttributeValueMemberN { return &types.AttributeValueMemberN{Value: v} }

func TestParseTimeReadsEveryStoredForm(t *testing.T) {
	want := time.Date(2024, 9, 16, 10, 20, 30, 0, time.UTC)
	for _, in := range []string{
		"2024-09-16T10:20:30Z", "2024-09-16T10:20:30.000000+0000", "2024-09-16T10:20:30.5+00:00",
		"2024-09-16T10:20:30", "2024-09-16 10:20:30.123456 +0000 UTC", "2024-09-16 10:20:30",
	} {
		got, ok := parseTime(in, nil)
		if !ok || got.Truncate(time.Second) != want {
			t.Errorf("%q -> %v %v, want %v", in, got, ok, want)
		}
	}
	if got, ok := parseTime("2024-09-16", nil); !ok || got != time.Date(2024, 9, 16, 0, 0, 0, 0, time.UTC) {
		t.Errorf("date only -> %v %v", got, ok)
	}
	if _, ok := parseTime("None", nil); ok {
		t.Error("None must not parse")
	}
	pacific, _ := time.LoadLocation("America/Los_Angeles")
	if got, _ := parseTime("2024-01-10T09:00:00", pacific); got.Hour() != 17 {
		t.Errorf("naked DocuSign time in Pacific -> %v", got)
	}
}

func TestDerivedIDIsStable(t *testing.T) {
	a := derivedID("cla_group_documents", "g", "icla", "2.0", "2024-01-01T00:00:00Z")
	b := derivedID("cla_group_documents", "g", "icla", "2.0", "2024-01-01T00:00:00Z")
	c := derivedID("cla_group_documents", "g", "icla", "2.0", "2024-01-02T00:00:00Z")
	if a != b || a == c {
		t.Errorf("derived ids: %s %s %s", a, b, c)
	}
}

func TestValidLogin(t *testing.T) {
	for in, want := range map[string]bool{"octocat": true, "a-b_c": true, "": false,
		"24d71d78-2266-46c0-a795-698419e50bdb": false, "https://github.com/octocat": false, "two words": false} {
		if validLogin(in) != want {
			t.Errorf("validLogin(%q) = %v, want %v", in, !want, want)
		}
	}
}

func TestConvertUserWritesIdentitiesAndEmails(t *testing.T) {
	b := newBatch("users")
	it := dynamo.Item{
		"user_id":              s("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"),
		"user_name":            s("Alice"),
		"lf_username":          s("alice"),
		"user_github_id":       n("1001"),
		"user_github_username": s("alice-gh"),
		"user_gitlab_id":       n("7"),
		"user_gitlab_username": s("https://gitlab.com/alice"),
		"lf_email":             s("Alice@Example.org"),
		"user_emails":          &types.AttributeValueMemberSS{Value: []string{"alice@example.org", "a2@example.org", "None"}},
		"date_created":         s("2021-05-25T00:00:00Z"),
	}
	if err := convertUser(context.Background(), b, it); err != nil {
		t.Fatal(err)
	}
	var users, identities, emails int
	for _, w := range b.writes {
		switch {
		case strings.HasPrefix(w.sql, "INSERT INTO users "):
			users++
			if w.args[2] != "Alice" {
				t.Errorf("name arg = %v", w.args[2])
			}
		case strings.HasPrefix(w.sql, "INSERT INTO user_identities"):
			identities++
		case strings.HasPrefix(w.sql, "INSERT INTO user_emails"):
			emails++
			if w.args[1] != strings.ToLower(w.args[1].(string)) {
				t.Errorf("e-mail not lower case: %v", w.args[1])
			}
		}
	}
	if users != 1 || identities != 2 || emails != 2 {
		t.Errorf("writes: users=%d identities=%d emails=%d", users, identities, emails)
	}
	if len(b.quarantine) != 1 || !strings.Contains(b.quarantine[0].reason, "gitlab login") {
		t.Errorf("quarantine = %+v", b.quarantine)
	}
	if b.writes[0].args[1] != "alice" {
		t.Errorf("username arg = %v", b.writes[0].args[1])
	}
}

func TestConvertProjectWritesDocumentsWithStableIDs(t *testing.T) {
	doc := func(name, created string) *types.AttributeValueMemberM {
		return &types.AttributeValueMemberM{Value: dynamo.Item{
			"document_major_version": s("2"), "document_minor_version": s("0"), "document_name": s(name),
			"document_creation_date": s(created),
		}}
	}
	it := dynamo.Item{
		"project_id":                   s("11111111-1111-4111-8111-111111111111"),
		"project_name":                 s(" Group A "),
		"project_icla_enabled":         &types.AttributeValueMemberBOOL{Value: true},
		"project_ccla_enabled":         s("false"),
		"project_individual_documents": &types.AttributeValueMemberL{Value: []types.AttributeValue{doc("v2", "2024-01-01T00:00:00Z"), doc("v2 again", "2024-06-01T00:00:00Z")}},
	}
	run := func() *batch {
		b := newBatch("projects")
		if err := convertProject(context.Background(), b, it); err != nil {
			t.Fatal(err)
		}
		return b
	}
	b1, b2 := run(), run()
	if len(b1.writes) != 3 || len(b1.quarantine) != 0 {
		t.Fatalf("writes=%d quarantine=%d", len(b1.writes), len(b1.quarantine))
	}
	if b1.writes[0].args[1] != "Group A" || b1.writes[0].args[5] != false {
		t.Errorf("group args = %v", b1.writes[0].args)
	}
	ids := map[any]bool{}
	for i := 1; i < 3; i++ {
		ids[b1.writes[i].args[0]] = true
		if b1.writes[i].args[0] != b2.writes[i].args[0] {
			t.Error("document id differs between runs")
		}
	}
	if len(ids) != 2 {
		t.Error("two documents with the same version must get two ids")
	}
}

func TestSelectSourcesKeepsImportOrder(t *testing.T) {
	got, err := selectSources([]string{"users", "projects"})
	if err != nil || len(got) != 2 || got[0].Name != "users" {
		t.Errorf("selectSources = %v %v", got, err)
	}
	if _, err := selectSources([]string{"signatures"}); err == nil {
		t.Error("an unknown table must be refused")
	}
}

func TestUUIDStrIsCanonical(t *testing.T) {
	for in, want := range map[string]string{
		"24D71D78-2266-46C0-A795-698419E50BDB":   "24d71d78-2266-46c0-a795-698419e50bdb",
		"'24d71d78-2266-46c0-a795-698419e50bdb'": "24d71d78-2266-46c0-a795-698419e50bdb",
		"None":                                   "", "not-a-uuid": "",
	} {
		if got := uuidStr(dynamo.Item{"x": s(in)}, "x"); got != want {
			t.Errorf("uuidStr(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestConvertClaGroupProjectQuarantinesIncompleteRows(t *testing.T) {
	for name, it := range map[string]dynamo.Item{
		"no project id": {"cla_group_id": s("11111111-1111-4111-8111-111111111111")},
		"no CLA Group":  {"project_sfid": s("a092M00001IV3znQAD")},
	} {
		b := newBatch("dev/projects-cla-groups")
		if err := convertClaGroupProject(context.Background(), b, it); err != nil {
			t.Fatal(err)
		}
		if len(b.writes) != 0 || len(b.quarantine) != 1 {
			t.Errorf("%s: writes=%d quarantine=%+v", name, len(b.writes), b.quarantine)
		}
	}
	b := newBatch("dev/projects-cla-groups")
	err := convertClaGroupProject(context.Background(), b, dynamo.Item{
		"project_sfid": s("a092M00001IV3znQAD"), "cla_group_id": s("11111111-1111-4111-8111-111111111111"), "foundation_sfid": s("a092M00001IV3znQAD"),
	})
	if err != nil || len(b.writes) != 1 || b.writes[0].ifNoRow == "" || b.writes[0].args[3] != true {
		t.Errorf("complete row: err=%v writes=%+v", err, b.writes)
	}
}

func TestDocumentsWithoutDateKeepDistinctIDs(t *testing.T) {
	doc := func(name string) *types.AttributeValueMemberM {
		return &types.AttributeValueMemberM{Value: dynamo.Item{"document_major_version": s("1"), "document_minor_version": s("0"), "document_name": s(name)}}
	}
	b := newBatch("dev/projects")
	err := convertProject(context.Background(), b, dynamo.Item{
		"project_id": s("11111111-1111-4111-8111-111111111111"), "project_name": s("G"),
		"project_corporate_documents": &types.AttributeValueMemberL{Value: []types.AttributeValue{doc("a"), doc("b")}},
	})
	if err != nil || len(b.writes) != 3 || b.writes[1].args[0] == b.writes[2].args[0] || len(b.quarantine) != 2 {
		t.Errorf("err=%v writes=%d quarantine=%d", err, len(b.writes), len(b.quarantine))
	}
}
