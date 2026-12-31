// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"encoding/json"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
)

func TestUsernameConfirmationMethod(t *testing.T) {
	account, err := sampleData().Account(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		email, login, id string
		expected         accountDecision
	}{
		{"a@example.org", "Octocat", "42", accountDecision{verdict: "matched"}},
		{"A@example.org", "another", "0", accountDecision{verdict: "matched"}},
		{"unverified@example.org", "OCTOCAT", "42", accountDecision{verdict: "matched", githubOnly: true}},
		{"", "octocat", "0", accountDecision{verdict: "mismatch"}},
		{"unverified@example.org", "another", "42", accountDecision{verdict: "mismatch"}},
	} {
		it := dynamo.Item{"lf_email": s(tc.email), "user_github_username": s(tc.login), "user_github_id": n(tc.id)}
		if got := decideAccount(account, it); got != tc.expected {
			t.Errorf("decision for %+v: %+v", tc, got)
		}
	}
	if decideAccount(nil, nil).verdict != "missing" {
		t.Fatal("missing account accepted")
	}
}

func testImportedValues(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := t.Context()
	f := sampleData()
	header := f.rows["projects"][0]
	delete(header, "foundation_sfid")
	header["project_external_id"] = s("sfid")
	link := f.rows["projects-cla-groups"][0]
	link["foundation_sfid"] = s("parent")
	f.rows["projects"] = append(f.rows["projects"], dynamo.Item{"project_id": s(uid(7)), "project_name": s("Second")})
	f.rows["repositories"] = []dynamo.Item{
		{"repository_id": s(uid(70)), "repository_project_id": s(uid(1)), "repository_type": s("GitHub"), "repository_name": s("one"), "repository_organization_name": s("org")},
		{"repository_id": s(uid(71)), "repository_project_id": s(uid(98)), "repository_type": s("GitLab"), "repository_name": s("two"), "repository_organization_name": s("org")},
	}
	// The older CCLA wins solely because of the GitLab group list. One
	// entry has history in approvals, the other only exists in that list.
	const group = "https://gitlab.example.org/org/team"
	ccla := f.rows["signatures"][1]
	ccla["signature_envelope_id"] = s(uid(92))
	f.rows["signatures"][5]["signature_envelope_id"] = s(uid(92))
	delete(ccla, "email_whitelist")
	delete(ccla, "domain_whitelist")
	ccla["gitlab_org_approval_list"] = &types.AttributeValueMemberL{Value: []types.AttributeValue{s(group), s(group + "/sub")}}
	f.rows["approvals"] = []dynamo.Item{
		{"approval_id": s(uid(24)), "signature_id": s(uid(11)), "approval_name": s(group), "approval_criteria": s("gitlabOrg"), "active": flagValue(true)},
	}
	// Both rows have the same handle. Only the winner has a verified email.
	f.rows["users"][1]["user_github_username"] = s("octocat")
	f.rows["users"][0]["user_emails"] = s("other@example.org")
	f.rows["users"][0]["user_gitlab_id"] = n("7")
	f.rows["users"][0]["user_gitlab_username"] = s("alice")
	run := func(clean bool) Report {
		t.Helper()
		opts := Options{Stage: "dev", Directory: f, Clean: clean, UserCheckTTL: time.Hour}
		reports, err := New(f, pool, slog.New(slog.NewTextHandler(io.Discard, nil)), opts).Run(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return reports[2]
	}
	check := func(sql string, args ...any) {
		t.Helper()
		var ok bool
		if err := pool.QueryRow(ctx, sql, args...).Scan(&ok); err != nil || !ok {
			t.Errorf("failed %s: %v", sql, err)
		}
	}
	verify := func() *Verification {
		t.Helper()
		conn, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		report, err := Verify(ctx, conn.Conn(), f, "dev", nil)
		if err != nil {
			t.Fatal(err)
		}
		return report
	}
	for _, clean := range []bool{true, false} {
		users := run(clean)
		if !clean && users.UserChecks.Reused != 3 {
			t.Errorf("expected three cached checks: %+v", users.UserChecks)
		}
		if users.UserChecks.GitHubOnly != 1 || users.UserChecks.Matched != 2 || users.Reasons["LF username confirmed only by GitHub login"] != 1 {
			t.Errorf("missing GitHub-only confirmation: %v", users.Reasons)
		}
		check(`SELECT count(*)=1 AND bool_and(source_id=$1) FROM import_quarantine
 WHERE warning AND reason='LF username confirmed only by GitHub login'`, uid(4))
		check(`SELECT count(*)=2 AND bool_and(active AND ccla_id=$1) AND bool_or(id=$2)
 FROM approval_list_entries WHERE criteria='gitlab_org'`, uid(11), uid(24))
		check(`SELECT g.legacy_foundation_sfid='parent' AND g.foundation_project_uid=$1
 AND p.project_uid=$2 AND NOT p.is_foundation
 FROM cla_group_projects p JOIN cla_groups g ON g.id=p.cla_group_id`, uid(51), uid(50))
		if v := verify(); len(v.Differences) != 0 || v.GitHubOnly != 1 {
			t.Errorf("clean comparison: GitHub-only=%d, differences=%v", v.GitHubOnly, v.Differences)
		}
		for _, rows := range f.rows {
			slices.Reverse(rows)
		}
	}
	testEnvelopeReport(t, pool, f)

	// Project links outrank an external ID, but never override an explicit foundation.
	link["foundation_sfid"] = s("sfid")
	if verify().Differences["projects: foundation"] != 1 {
		t.Error("missed a different linked foundation")
	}
	run(false)
	check(`SELECT is_foundation FROM cla_group_projects`)
	link["foundation_sfid"] = s("parent")
	header["foundation_sfid"] = s("sfid")
	run(false)
	check(`SELECT legacy_foundation_sfid='sfid' AND foundation_project_uid=$1 FROM cla_groups WHERE name='A'`, uid(50))
	check(`SELECT count(*)=1 FROM import_quarantine WHERE source_table='dev/projects' AND warning
 AND reason='conflicting CLA Group foundations' AND source_id=$1`, uid(1))
	if v := verify(); len(v.Differences) != 0 {
		t.Errorf("explicit foundation: %v", v.Differences)
	}
	delete(header, "foundation_sfid")
	delete(link, "foundation_sfid")
	run(false)
	check(`SELECT legacy_foundation_sfid='sfid' AND foundation_project_uid=$1 FROM cla_groups WHERE name='A'`, uid(50))
	check(`SELECT count(*)=0 FROM import_quarantine WHERE reason='conflicting CLA Group foundations'`)

	// A repeated parent is unambiguous. Different parents must not depend on scan order.
	link["foundation_sfid"] = s("parent")
	other := dynamo.Item{"cla_group_id": s(uid(1)), "project_sfid": s("parent"), "foundation_sfid": s("parent")}
	links := []dynamo.Item{link, other}
	f.rows["projects-cla-groups"] = links
	run(false)
	check(`SELECT legacy_foundation_sfid='parent' AND foundation_project_uid=$1 FROM cla_groups WHERE name='A'`, uid(51))
	other["foundation_sfid"] = s("sfid")
	for range 2 {
		slices.Reverse(links)
		run(false)
		check(`SELECT legacy_foundation_sfid IS NULL AND foundation_project_uid IS NULL FROM cla_groups WHERE name='A'`)
		check(`SELECT count(*)=1 FROM import_quarantine WHERE reason='conflicting CLA Group foundations' AND warning`)
		if v := verify(); len(v.Differences) != 0 {
			t.Errorf("ambiguous foundation: %v", v.Differences)
		}
	}
	f.rows["projects-cla-groups"] = []dynamo.Item{link}
	link["foundation_sfid"] = s("offline")
	opts := Options{Stage: "dev", Directory: f, Clean: true, UserCheckTTL: time.Hour}
	if _, err := New(f, pool, slog.New(slog.NewTextHandler(io.Discard, nil)), opts).Run(ctx); err == nil || !strings.Contains(err.Error(), "parent lookup failed") {
		t.Fatalf("parent preflight failure: %v", err)
	}
	check(`SELECT count(*)=2 FROM cla_group_projects`)
	link["foundation_sfid"] = s("unmapped")
	run(true)
	check(`SELECT legacy_foundation_sfid='unmapped' AND foundation_project_uid IS NULL FROM cla_groups WHERE name='A'`)
	if v := verify(); len(v.Differences) != 0 {
		t.Errorf("unmapped foundation: %v", v.Differences)
	}
	link["foundation_sfid"] = s("parent")
	run(false)
	check(`SELECT count(*)=0 FROM import_quarantine WHERE reason='foundation unmapped'`)
	// A legacy hit with a usable handle cannot say which evidence matched.
	// Keep the cached mismatch, but refresh both ambiguous positive decisions.
	if _, err := pool.Exec(ctx, `UPDATE import_user_checks SET github_only=NULL`); err != nil {
		t.Fatal(err)
	}
	users := run(false)
	if users.UserChecks.Reused != 1 || users.UserChecks.GitHubOnly != 1 {
		t.Errorf("legacy cache decisions: %+v", users.UserChecks)
	}
	check(`SELECT count(*)=1 AND bool_and(source_id=$1) FROM import_user_checks WHERE github_only`, uid(4))
	if _, err := pool.Exec(ctx, `
 INSERT INTO user_identities (id,user_id,provider,external_id) SELECT gen_random_uuid(),id,'gitlab',99 FROM users WHERE username='alice';
 INSERT INTO user_emails (user_id,email,is_lf_email) SELECT id,'extra@example.org',false FROM users WHERE username='alice';
 UPDATE users SET note='incorrect' WHERE username IS NULL;
 UPDATE users SET username='another' WHERE username='alice';
 UPDATE users SET username='alice' WHERE username IS NULL;
 DELETE FROM user_identities WHERE provider='github' AND external_id=42;
 UPDATE user_identities SET login='changed' WHERE provider='gitlab';
 DELETE FROM user_emails WHERE email='other@example.org';
 UPDATE user_emails SET is_lf_email=false WHERE email='a@example.org';
 UPDATE cla_groups SET foundation_project_uid=NULL, icla_enabled=false, ccla_enabled=false, ccla_requires_icla=true WHERE name='A';
 UPDATE cla_group_projects SET cla_group_id=(SELECT id FROM cla_groups WHERE name='Second');
 UPDATE repositories SET is_remote_deleted=true, was_cla_enforced=true WHERE name='two';
 UPDATE repositories SET cla_group_id=(SELECT id FROM cla_groups WHERE name='Second'), enabled=false WHERE name='one';
 UPDATE approval_list_entries SET active=false WHERE criteria='gitlab_org' AND value LIKE '%/sub'`); err != nil {
		t.Fatal(err)
	}
	diffs := verify().Differences
	for name, want := range map[string]int64{
		"user_identities: unexpected":         1,
		"user_emails: unexpected":             1,
		"users: profile":                      1,
		"users: username":                     2,
		"user_identities: missing or changed": 2,
		"user_emails: missing or changed":     2,
		"projects: CLA switches":              1,
		"projects: foundation mapping":        1,
		"projects-cla-groups: CLA Group":      1,
		"repositories: CLA Group":             1,
		"repositories: enforcement":           2,
		"missing active approval":             1,
	} {
		if diffs[name] != want {
			t.Errorf("expected %s=%d, got %v", name, want, diffs)
		}
	}
}

func TestEnvelopeReview(t *testing.T) {
	const prefix = `{"stage":"dev","checked_at":"2020-05-04T20:01:02Z","records":[`
	entry := `{"signature_id":"` + uid(16) + `","envelope_id":"` + uid(92) + `","kind":"icla","status":"sent","approved":false}`
	raw := prefix + entry + "]}"
	for _, text := range []string{
		"",
		"{}",
		prefix + "]}",
		raw + "{}",
		raw + "garbage",
		prefix + entry + "," + entry + "]}",
		prefix + entry + "," + strings.NewReplacer(uid(16), uid(17), "sent", "voided").Replace(entry) + "]}",
		strings.Replace(raw, "dev", "prod", 1),
		strings.Replace(raw, "2020", "2999", 1),
		strings.Replace(raw, "icla", "acknowledgement", 1),
		strings.Replace(raw, "sent", "completed", 1),
		strings.Replace(raw, "sent", "private@example.org", 1),
		strings.Replace(raw, "false", "null", 1),
		strings.Replace(raw, `,"approved":false`, "", 1),
		strings.Replace(raw, uid(92), "unusable", 1),
		strings.Replace(raw, uid(16), "00000000-0000-0000-0000-000000000000", 1),
		strings.Replace(raw, "false", `false,"email":"private@example.org"`, 1),
	} {
		if _, err := readEnvelopeReview(strings.NewReader(text), "dev"); err == nil || !strings.HasPrefix(err.Error(), "invalid envelope review") || strings.Contains(err.Error(), "private") {
			t.Errorf("invalid input should have a safe diagnostic: %v", err)
		}
	}
	review, err := readEnvelopeReview(strings.NewReader(raw), "dev")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		row  string
		want string
	}{
		{"", "envelope review: missing agreement"},
		{`{"kind":"icla","approved":true,"docusign_envelope_id":"` + uid(92) + `"}`, "envelope review: changed agreement"},
		{`{"kind":"icla","approved":false,"docusign_envelope_id":"` + uid(93) + `"}`, "envelope review: changed agreement"},
		{`{"kind":"acknowledgement","approved":false,"docusign_envelope_id":"` + uid(92) + `"}`, "envelope review: changed agreement"},
		{`{"kind":"icla","approved":false,"docusign_envelope_id":"` + uid(92) + `"}`, ""},
	} {
		people := &signatureSet{rows: map[string][]byte{}}
		if tc.row != "" {
			people.rows[uid(16)] = []byte(tc.row)
		}
		v := &Verification{Differences: map[string]int64{}}
		if err := v.checkEnvelopes(review, nil, people); err != nil {
			t.Fatal(err)
		}
		if tc.want == "" {
			if len(v.Differences) != 0 || v.EnvelopeReview.Groups["icla/sent"] != (EnvelopeCount{Rows: 1}) {
				t.Errorf("inactive agreement missing: %+v", v)
			}
		} else if v.Differences[tc.want] != 1 || v.EnvelopeReview.Matched != 0 {
			t.Errorf("expected %s: %+v", tc.want, v)
		}
	}
}

func testEnvelopeReport(t *testing.T, pool *pgxpool.Pool, f *fixture) {
	t.Helper()
	ctx := t.Context()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	// A repeated envelope is not a repeated signature.
	raw := `{"stage":"dev","checked_at":"2020-05-04T20:01:02Z","records":[
 {"kind":"ccla","signature_id":"` + uid(11) + `","envelope_id":"` + uid(92) + `","status":"voided","approved":true},
 {"kind":"icla","signature_id":"` + uid(16) + `","envelope_id":"` + uid(92) + `","status":"voided","approved":true}]}`
	v, err := Verify(ctx, conn.Conn(), f, "dev", &VerificationInputs{EnvelopeReview: strings.NewReader(raw)})
	if err != nil {
		t.Fatal(err)
	}
	r := v.EnvelopeReview
	if len(v.Differences) != 0 || r == nil || r.Matched != 2 || r.Expected != 2 || r.CheckedAt.IsZero() {
		t.Fatalf("unexpected envelope report: %+v %v", r, v.Differences)
	}
	for _, k := range []string{"ccla/voided", "icla/voided"} {
		if r.Groups[k] != (EnvelopeCount{Rows: 1, Approved: 1}) {
			t.Errorf("wrong count for %s", k)
		}
	}
	b, err := json.Marshal(v)
	if err != nil || strings.Contains(string(b), uid(11)) || strings.Contains(string(b), uid(16)) || strings.Contains(string(b), uid(92)) {
		t.Fatal("review must emit aggregate counts only")
	}
}
