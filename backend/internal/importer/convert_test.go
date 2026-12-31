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
	"github.com/linuxfoundation/lfx-easycla/backend/internal/platform"
)

func newBatch(source string) *batch { return &batch{source: source, plan: newSelection(nil)} }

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
	b.plan.candidates["aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"] = userChoice{id: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", username: "alice"}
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
			"document_s3_url":        s("https://cla-signature-files-dev.s3.amazonaws.com/example.pdf"),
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
		b := newBatch("dev/projects")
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
	if err != nil || len(got) != 2 || got[0].Name != "projects" {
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
	if err != nil || len(b.writes) != 1 || b.writes[0].probe == "" || b.writes[0].args[3] != true {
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
	if err != nil || len(b.writes) != 3 || b.writes[1].args[0] == b.writes[2].args[0] || len(b.quarantine) != 4 {
		t.Fatalf("err=%v writes=%d quarantine=%d", err, len(b.writes), len(b.quarantine))
	}
	seen := map[[2]string]bool{}
	for _, q := range b.quarantine {
		k := [2]string{q.id, q.reason}
		if !q.warning || seen[k] {
			t.Error("one warning per document and reason required")
		}
		seen[k] = true
	}
}

func TestFirstManagerRequiresSupport(t *testing.T) {
	for _, tc := range []struct {
		name string
		acl  types.AttributeValue
		want bool
	}{
		{"absent", nil, false},
		{"empty", &types.AttributeValueMemberL{}, false},
		{"null", &types.AttributeValueMemberNULL{Value: true}, false},
		{"malformed", n("1"), true},
		{"confirmed", s("alice"), false},
		{"mixed", &types.AttributeValueMemberSS{Value: []string{"missing", "alice"}}, false},
		{"unconfirmed", &types.AttributeValueMemberSS{Value: []string{"missing"}}, true},
		{"duplicate", &types.AttributeValueMemberL{Value: []types.AttributeValue{s("missing"), s("missing")}}, true},
		{"provider only", s("github:1001"), true},
		{"unusable entry", &types.AttributeValueMemberL{Value: []types.AttributeValue{s("")}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := sampleData().rows["signatures"][1]
			if tc.acl == nil {
				delete(it, "signature_acl")
			} else {
				it["signature_acl"] = tc.acl
			}
			b := newBatch("dev/signatures:ccla")
			b.plan.accounts["alice"] = &platform.Account{Username: "alice"}
			if err := convertCCLA(t.Context(), b, it); err != nil {
				t.Fatal(err)
			}
			args := b.writes[0].args
			if got := args[len(args)-1]; got != tc.want {
				t.Errorf("first_manager_requires_support = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestConvertCCLAWritesManagersAndLists(t *testing.T) {
	it := dynamo.Item{
		"signature_id": s("cc1aaaaa-0000-4000-8000-000000000001"), "signature_type": s("ccla"), "signature_reference_type": s("company"),
		"signature_reference_id": s("eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"), "signature_project_id": s("11111111-1111-4111-8111-111111111111"),
		"signature_signed": &types.AttributeValueMemberBOOL{Value: true}, "signature_approved": &types.AttributeValueMemberBOOL{Value: true},
		"signature_acl":   &types.AttributeValueMemberSS{Value: []string{"alice", "github:1001", "bob"}},
		"email_whitelist": &types.AttributeValueMemberSS{Value: []string{"Dev@Example.org"}}, "domain_whitelist": &types.AttributeValueMemberL{Value: []types.AttributeValue{s("example.org")}},
		"user_docusign_raw_xml": s("<x><EnvelopeID>ABC-123</EnvelopeID></x>"), "signature_envelope_id": s("other"),
		"user_docusign_date_signed": s("2024-01-10T09:00:00"), "signing_entity_name": s("Example Inc."),
	}
	b := newBatch("dev/signatures:ccla")
	b.plan.accounts["alice"] = &platform.Account{Username: "alice"}
	b.plan.accounts["bob"] = &platform.Account{Username: "bob"}
	if err := convertCCLA(context.Background(), b, it); err != nil {
		t.Fatal(err)
	}
	if len(b.quarantine) != 0 {
		t.Fatalf("quarantine = %+v", b.quarantine)
	}
	ccla := b.writes[0]
	if want := "contract-group/" + ccla.args[1].(string) + "/ccla/" + ccla.args[2].(string) + "/" + ccla.id + ".pdf"; ccla.args[10] != want {
		t.Errorf("CCLA PDF key = %v, want %s", ccla.args[10], want)
	}
	if ccla.probe == "" || ccla.args[9] != "abc-123" || ccla.args[6] != "Example Inc." {
		t.Errorf("ccla write: probe=%v envelope=%v name=%v", ccla.probe != "", ccla.args[9], ccla.args[6])
	}
	if signed, ok := ccla.args[5].(time.Time); !ok || signed.Hour() != 17 {
		t.Errorf("signed_on must be the DocuSign time read as Pacific, got %v", ccla.args[5])
	}
	var managers, listUpdates, listInserts, closes int
	for _, w := range b.writes[1:] {
		switch {
		case strings.HasPrefix(w.sql, "INSERT INTO ccla_managers"):
			managers++
		case strings.HasPrefix(w.sql, "UPDATE approval_list_entries SET active = true"):
			listUpdates++
		case strings.HasPrefix(w.sql, "INSERT INTO approval_list_entries"):
			listInserts++
			if w.args[2] != strings.ToLower(w.args[2].(string)) {
				t.Errorf("list value not lower case: %v", w.args[2])
			}
		case strings.HasPrefix(w.sql, "UPDATE approval_list_entries SET active = false"):
			closes++
		}
	}
	if managers != 2 || listUpdates != 0 || listInserts != 2 || closes != 1 {
		t.Errorf("managers=%d updates=%d inserts=%d closes=%d", managers, listUpdates, listInserts, closes)
	}
	// an empty ACL must send an empty array to the DELETE, never NULL
	delete(it, "signature_acl")
	b = newBatch("dev/signatures:ccla")
	_ = convertCCLA(context.Background(), b, it)
	for _, w := range b.writes {
		if strings.HasPrefix(w.sql, "DELETE FROM ccla_managers") {
			if arr, ok := w.args[1].([]string); !ok || arr == nil {
				t.Errorf("DELETE argument must be an empty array, got %#v", w.args[1])
			}
		}
	}
}

func docuSignAnswer(status string) string {
	return `<DocuSignEnvelopeInformation xmlns="http://www.docusign.net/API/3.0">
		<EnvelopeStatus>
			<RecipientStatuses><RecipientStatus><Status>Completed</Status></RecipientStatus></RecipientStatuses>
			<Status>` + status + `</Status>
		</EnvelopeStatus>
	</DocuSignEnvelopeInformation>`
}

func TestUnsignedEnvelopeStatus(t *testing.T) {
	const completed = "unsigned row with a completed DocuSign answer"
	for _, tc := range []struct{ name, answer, reason string }{
		{"completed", docuSignAnswer("Completed"), completed},
		{"recipient only", docuSignAnswer("Sent"), "unsigned"},
		{"voided", docuSignAnswer("Voided"), "unsigned"},
		{"no answer", "", "unsigned"},
		{"incomplete", "<DocuSignEnvelopeInformation><EnvelopeStatus><Status>Completed</Status>", "unsigned"},
		{"unrelated text", "<DocuSignEnvelopeInformation><Note>Completed</Note></DocuSignEnvelopeInformation>", "unsigned"},
		{"ambiguous", docuSignAnswer("Sent</Status><Status>Completed"), "unsigned"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := dynamo.Item{"signature_id": s(uid(7)), "signature_type": s("ccla"),
				"signature_signed": flagValue(false), "user_docusign_raw_xml": s(tc.answer)}
			b := newBatch("dev/signatures:ccla")
			if err := convertCCLA(t.Context(), b, it); err != nil {
				t.Fatal(err)
			}
			if len(b.writes) != 0 || len(b.quarantine) != 1 || b.quarantine[0].reason != tc.reason {
				t.Errorf("writes=%d quarantine=%+v, want %s", len(b.writes), b.quarantine, tc.reason)
			}
		})
	}
}

func TestConvertUserSignatureKindsAndFallbacks(t *testing.T) {
	base := func() dynamo.Item {
		return dynamo.Item{
			"signature_id": s("51000000-0000-4000-8000-000000000001"), "signature_type": s("cla"),
			"signature_reference_id": s("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"), "signature_project_id": s("11111111-1111-4111-8111-111111111111"),
			"signature_signed": &types.AttributeValueMemberBOOL{Value: true}, "signature_approved": &types.AttributeValueMemberBOOL{Value: true},
			"signature_acl": &types.AttributeValueMemberSS{Value: []string{"github:4242"}}, "signature_return_url_type": s("Gerrit"),
			"date_created": s("2024-01-01T00:00:00Z"), "user_email": s("Alice@Example.org"),
		}
	}
	run := func(it dynamo.Item) *batch {
		b := newBatch("dev/signatures:user")
		b.plan.candidates[uuidStr(it, "signature_reference_id")] = userChoice{id: uid(9)}
		if err := convertUserSignature(context.Background(), b, it); err != nil {
			t.Fatal(err)
		}
		return b
	}
	b := run(base())
	w := b.writes[0]
	want := "contract-group/11111111-1111-4111-8111-111111111111/icla/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa/" + w.id + ".pdf"
	if w.args[4] != uid(9) || w.args[10] != want {
		t.Errorf("merged ICLA user=%v key=%v, want original PDF %s", w.args[4], w.args[10], want)
	}
	if w.args[1] != "icla" || w.args[3] != nil || w.args[8] != "github" || w.args[17] != int64(4242) || w.args[16] != "alice@example.org" {
		t.Errorf("icla args: kind=%v ccla=%v via=%v github=%v email=%v", w.args[1], w.args[3], w.args[8], w.args[17], w.args[16])
	}
	if signed, ok := w.args[7].(time.Time); !ok || signed.Year() != 2024 {
		t.Errorf("signed_on falls back to the creation time, got %v", w.args[7])
	}
	it := base()
	it["signature_user_ccla_company_id"] = s("eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee")
	for _, kind := range []string{"cla", "ecla"} {
		it["signature_type"] = s(kind)
		if w := run(it).writes[0]; w.args[1] != "acknowledgement" || w.args[3] != "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee" || w.args[10] != nil {
			t.Errorf("%s acknowledgement kind=%v company=%v key=%v", kind, w.args[1], w.args[3], w.args[10])
		}
	}
	it = base()
	it["signature_type"] = s("ecla")
	if b := run(it); len(b.writes) != 0 || len(b.quarantine) != 1 || b.quarantine[0].reason != "acknowledgement without a company" {
		t.Errorf("ecla without a company: writes=%d quarantine=%+v", len(b.writes), b.quarantine)
	}
	it = base()
	it["signature_signed"] = &types.AttributeValueMemberBOOL{Value: false}
	it["user_docusign_raw_xml"] = s(docuSignAnswer("Completed"))
	if b := run(it); len(b.writes) != 0 || len(b.quarantine) != 1 || b.quarantine[0].reason != "unsigned row with a completed DocuSign answer" {
		t.Errorf("unsigned but completed: writes=%d quarantine=%+v", len(b.writes), b.quarantine)
	}
}

func TestConvertApprovalCompanyEventAndOrganizations(t *testing.T) {
	b := newBatch("dev/approvals")
	_ = convertApproval(context.Background(), b, dynamo.Item{
		"approval_id": s("a9900000-0000-4000-8000-000000000001"), "signature_id": s("cc1aaaaa-0000-4000-8000-000000000001"),
		"approval_criteria": s("githubUsername"), "approval_name": s(" octocat "), "active": &types.AttributeValueMemberBOOL{Value: true},
	})
	if len(b.writes) != 1 || b.writes[0].args[2] != "github_username" || b.writes[0].args[3] != "octocat" || b.writes[0].probe == "" {
		t.Errorf("approval write: %+v", b.writes)
	}
	b = newBatch("dev/companies")
	b.plan.directory = &fixture{}
	_ = convertCompany(context.Background(), b, dynamo.Item{
		"company_id": s("eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"), "company_name": s("Example"), "company_external_id": s("0014100000Te02DAAR"),
	})
	if len(b.writes) != 1 || b.writes[0].args[1] != "0014100000Te02DAAR" || b.writes[0].args[3] != "Example" {
		t.Errorf("company write: %+v", b.writes)
	}
	b = newBatch("dev/companies")
	_ = convertCompany(context.Background(), b, dynamo.Item{"company_id": s("eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"), "company_name": s("E"), "company_external_id": s("not-an-account")})
	if b.writes[0].args[1] != nil || b.writes[0].args[7] != "not-an-account" || len(b.quarantine) != 1 || !b.quarantine[0].warning {
		t.Errorf("a non-Account external id must not become b2b_org_uid: %v", b.writes[0].args[1])
	}
	b = newBatch("dev/events")
	_ = convertEvent(context.Background(), b, dynamo.Item{
		"event_id": s("e0000000-0000-4000-8000-000000000001"), "event_type": s("CLAGroupCreated"), "event_time": s("2024-03-01T10:00:00Z"),
		"event_user_id": s("not-a-uuid"), "event_project_id": s("a092M00001IV3znQAD"), "date_created": s("01-03-2024"),
	})
	if len(b.writes) != 1 || b.writes[0].args[3] != nil || b.writes[0].args[6] != nil || b.writes[0].args[14] == nil || b.writes[0].args[15] == nil {
		t.Errorf("event write: %+v", b.writes)
	}
	if !strings.Contains(b.writes[0].args[14].(string), "a092M00001IV3znQAD") {
		t.Errorf("legacy json must carry the Salesforce id: %v", b.writes[0].args[14])
	}
	b = newBatch("dev/events")
	_ = convertEvent(context.Background(), b, dynamo.Item{"event_id": s("e0000000-0000-4000-8000-000000000002"), "event_type": s("X")})
	if len(b.writes) != 0 || len(b.quarantine) != 1 {
		t.Errorf("event without a time must be quarantined: %+v", b.quarantine)
	}
	b = newBatch("dev/github-orgs")
	_ = convertGitHubOrg(context.Background(), b, dynamo.Item{"organization_name": s("CNCF"), "organization_installation_id": n("77"), "skip_cla": &types.AttributeValueMemberM{Value: dynamo.Item{"bot": s("dependabot")}}})
	if len(b.writes) != 1 || b.writes[0].args[0] != derivedID("github_organizations", "cncf").String() || b.writes[0].args[2] != int64(77) || b.writes[0].args[9] == nil {
		t.Errorf("github org write: %+v", b.writes)
	}
	b = newBatch("dev/gitlab-orgs")
	_ = convertGitLabGroup(context.Background(), b, dynamo.Item{"organization_id": s("91000000-0000-4000-8000-000000000001"), "organization_name": s("g"), "external_gitlab_group_id": n("5")})
	if len(b.writes) != 1 || b.writes[0].args[1] != int64(5) {
		t.Errorf("gitlab group write: %+v", b.writes)
	}
	b = newBatch("dev/gerrit-instances")
	_ = convertGerrit(context.Background(), b, dynamo.Item{"gerrit_id": s("92000000-0000-4000-8000-000000000001"), "project_id": s("11111111-1111-4111-8111-111111111111"), "gerrit_name": s("gerrit")})
	if len(b.writes) != 1 || b.writes[0].probe == "" {
		t.Errorf("gerrit write: %+v", b.writes)
	}
	b = newBatch("dev/repositories")
	_ = convertRepository(context.Background(), b, dynamo.Item{"repository_id": s("93000000-0000-4000-8000-000000000001"), "repository_type": s("GitHub"), "repository_organization_name": s("o"), "repository_name": s("r"), "repository_sfdc_id": s("a092M00001IV3znQAD")})
	if len(b.writes) != 1 || b.writes[0].args[2] != "github" || b.writes[0].args[8] != "a092M00001IV3znQAD" {
		t.Errorf("repository write: %+v", b.writes)
	}
	b = newBatch("dev/cla-manager-requests")
	b.plan.accounts["alice"] = &platform.Account{Username: "alice"}
	_ = convertManagerRequest(context.Background(), b, dynamo.Item{"request_id": s("94000000-0000-4000-8000-000000000001"), "project_id": s("11111111-1111-4111-8111-111111111111"), "company_id": s("eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"), "user_id": s("alice"), "status": s("Approved")})
	if len(b.writes) != 1 || b.writes[0].args[6] != "approved" || b.writes[0].probe == "" {
		t.Errorf("request write: %+v", b.writes)
	}
}

func TestCompanyRequiresVerifiedOrg(t *testing.T) {
	for _, tc := range []struct {
		external string
		offline  bool
		want     any
		calls    int
	}{
		{companyAccount, false, companyAccount, 1},
		{companyAccount[:15], false, companyAccount, 1},
		{"0014100000Te02EAAR", false, nil, 1},
		{"a094100000Te02DAAR", false, nil, 0},
		{"", false, nil, 0},
		{companyAccount, true, nil, 0},
	} {
		b := newBatch("dev/companies")
		f := &fixture{}
		if !tc.offline {
			b.plan.directory = f
		}
		for i := range 2 {
			row := dynamo.Item{"company_id": s(uid(i)), "company_name": s("Example"), "company_external_id": s(tc.external)}
			if err := convertCompany(t.Context(), b, row); err != nil {
				t.Fatal(err)
			}
			if len(b.writes) != i+1 || b.writes[i].args[1] != tc.want || b.writes[i].args[7] != nullable(tc.external) {
				t.Fatalf("%+v: company write %+v", tc, b.writes)
			}
			if tc.want == nil && (len(b.quarantine) != i+1 || !b.quarantine[i].warning || b.quarantine[i].id != uid(i)) {
				t.Fatalf("%+v: missing company warning %+v", tc, b.quarantine)
			}
		}
		if f.orgCalls != tc.calls || (tc.want != nil && len(b.quarantine) != 0) {
			t.Errorf("%+v: calls=%d warnings=%+v", tc, f.orgCalls, b.quarantine)
		}
	}
}

func TestDocumentStorageKeys(t *testing.T) {
	const base = "https://cla-signature-files-prod.s3.amazonaws.com/"
	for _, tc := range []struct {
		stage, url string
		want       any
	}{
		{"prod", base + "contract-group/a/template/Example+Group.pdf", "contract-group/a/template/Example Group.pdf"},
		{"prod", base + "old%20files/Test%2B1.pdf", "old files/Test+1.pdf"},
		{"prod", "https://cla-signature-files-prod.s3.us-east-1.amazonaws.com/v1.pdf", "v1.pdf"},
		{"dev", "https://cla-signature-files-dev.s3.amazonaws.com/docs/file.pdf", "docs/file.pdf"},
		{"dev", base + "contract-group/a/template/prod.pdf", nil},
		{"prod", "https://cla-signature-files-prod.s3.amazonaws.com.invalid/file.pdf", nil},
		{"prod", "https://other.invalid/doc.pdf", nil},
		{"prod", base + "bad%ZZ.pdf", nil},
		{"prod", base + "bad%FF.pdf", nil},
		{"prod", base, nil},
		{"prod", "", nil},
	} {
		b := newBatch(tc.stage + "/projects")
		doc := dynamo.Item{"document_major_version": n("1"), "document_creation_date": s("2024-01-01"), "document_s3_url": s(tc.url)}
		if err := convertDocument(b, uid(1), "icla", 0, doc); err != nil {
			t.Fatal(err)
		}
		if len(b.writes) != 1 || b.writes[0].args[8] != tc.want {
			t.Errorf("%s %q: expected key %v", tc.stage, tc.url, tc.want)
		}
		if tc.want == nil {
			if len(b.quarantine) != 1 || !b.quarantine[0].warning || b.quarantine[0].id != b.writes[0].args[0] {
				t.Errorf("missing document warning for %q", tc.url)
			}
		} else if len(b.quarantine) != 0 {
			t.Errorf("unexpected warning for %q", tc.url)
		}
	}
}

func TestLegacyStorageDocuments(t *testing.T) {
	const dev = "https://cla-signature-files-dev.s3.amazonaws.com/"
	for _, tc := range []struct {
		content, url, fileID string
		want                 any
	}{
		{"storage+pdf", "", uid(70), uid(70)},
		{"storage+pdf", "", "old/Key+Name", "old/Key+Name"},
		{"storage+pdf", dev + "group.pdf", uid(70), "group.pdf"},
		{"storage+pdf", "https://cla-signature-files-prod.s3.amazonaws.com/doc.pdf", uid(70), nil},
		{"storage+pdf", "", "https://other.invalid/doc.pdf", nil},
		{"storage+pdf", "", "", nil},
		{"application/pdf", "", uid(70), nil},
	} {
		b := newBatch("dev/projects")
		doc := dynamo.Item{"document_major_version": n("1"), "document_creation_date": s("2024-01-01"),
			"document_content_type": s(tc.content), "document_s3_url": s(tc.url), "document_file_id": s(tc.fileID)}
		if err := convertDocument(b, uid(1), "icla", 0, doc); err != nil {
			t.Fatal(err)
		}
		if len(b.writes) != 1 || b.writes[0].args[8] != tc.want || (len(b.quarantine) != 0) != (tc.want == nil) {
			t.Errorf("incorrect key or warning for %+v", tc)
		}
	}
}
