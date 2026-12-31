// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/db"
	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
	"github.com/linuxfoundation/lfx-easycla/backend/internal/platform"
)

type fixture struct {
	rows                    map[string][]dynamo.Item
	interrupt, unavailable  string
	authError, projectError error
	orgError                error
	onAccount               func()
	orgCalls                int
	noOrg                   bool
}

const companyAccount = "0014100000Te02DAAR"

func (f *fixture) B2BOrg(_ context.Context, id string) (string, error) {
	f.orgCalls++
	if f.orgError != nil || f.noOrg || (id != companyAccount && id != companyAccount[:15]) {
		return "", f.orgError
	}
	return companyAccount, nil
}

func (f *fixture) Account(_ context.Context, name string) (*platform.Account, error) {
	if f.onAccount != nil {
		f.onAccount()
	}
	if f.authError != nil {
		return nil, f.authError
	}
	if name != "alice" {
		return nil, nil
	}
	var account platform.Account
	err := json.Unmarshal([]byte(`{"username":"alice","emails":[{"email":"a@example.org","verified":true},{"email":"unverified@example.org","verified":false}],"logins":[{"provider":"github","handle":"octocat"}]}`), &account)
	return &account, err
}

func (f *fixture) Project(_ context.Context, legacy string) (string, error) {
	if f.projectError != nil {
		return "", f.projectError
	}
	switch legacy {
	case "sfid":
		return uid(50), nil
	case "parent":
		return uid(51), nil
	case "offline":
		return "", errors.New("parent lookup failed")
	}
	return "", nil
}

func (f *fixture) Describe(_ context.Context, name string) (int64, error) {
	if name == f.unavailable {
		return 0, errors.New("source unavailable")
	}
	return int64(len(f.rows[name])), nil
}

func (f *fixture) Scan(_ context.Context, name string, key dynamo.Key, fields []string, visit func(dynamo.Page) error) error {
	if name == "gitlab-orgs" && (len(fields) == 0 || slices.Contains(fields, "auth_info")) {
		return errors.New("GitLab OAuth data requested")
	}
	rows := f.rows[name]
	if len(rows) == 0 {
		return visit(dynamo.Page{})
	}
	start := 0
	if key != nil {
		if name != "companies" || str(key, "range") != "9007199254740993" || str(key, "id") != "resume" {
			return errors.New("wrong typed checkpoint")
		}
		start = 1
	}
	for i := start; i < len(rows); i++ {
		row := rows[i]
		if len(fields) > 0 {
			row = dynamo.Item{}
			for _, k := range fields {
				if v := rows[i][k]; v != nil {
					row[k] = v
				}
				if name == "gitlab-orgs" && strings.Contains(k, "token") {
					return errors.New("token projected")
				}
			}
		}
		page := dynamo.Page{Items: []dynamo.Item{row}}
		if i+1 < len(rows) {
			page.LastKey = dynamo.Key{"id": s("resume"), "range": n("9007199254740993")}
		}
		if err := visit(page); err != nil {
			return err
		}
		if name == f.interrupt {
			return errors.New("interrupted")
		}
	}
	return nil
}

func uid(i int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", i) }
func flagValue(v bool) *types.AttributeValueMemberBOOL {
	return &types.AttributeValueMemberBOOL{Value: v}
}
func sampleData() *fixture {
	sig := func(id, user int, kind, day string) dynamo.Item {
		return dynamo.Item{"signature_id": s(uid(id)), "signature_reference_id": s(uid(user)), "signature_project_id": s(uid(1)), "signature_type": s(kind), "signed_on": s(day), "signature_signed": flagValue(true), "signature_approved": flagValue(true)}
	}
	entry := func(id int, day string, active bool) dynamo.Item {
		return dynamo.Item{"approval_id": s(uid(id)), "signature_id": s(uid(11)), "approval_name": s("A@example.org"), "approval_criteria": s("email"), "active": flagValue(active), "date_added": s(day)}
	}
	ccla := sig(11, 2, "ccla", "2022-01-01")
	ccla["signature_acl"] = &types.AttributeValueMemberSS{Value: []string{"alice", "missing", "github:1"}}
	ccla["email_whitelist"] = s("a@example.org")
	ccla["domain_whitelist"] = s("example.org")
	ack := sig(13, 4, "cla", "2022-02-01")
	ack["signature_user_ccla_company_id"] = s(uid(2))
	auto := sig(14, 3, "ecla", "2022-01-31")
	auto["signature_user_ccla_company_id"] = s(uid(2))
	unsigned := sig(15, 3, "cla", "2023-02-01")
	unsigned["signature_signed"] = flagValue(false)
	unsigned["user_docusign_raw_xml"] = s(docuSignAnswer("Completed"))
	doc := func(u string) *types.AttributeValueMemberM {
		return &types.AttributeValueMemberM{Value: dynamo.Item{"document_major_version": n("1"), "document_creation_date": s("2024-01-01"), "document_s3_url": s(u)}}
	}
	stored := &types.AttributeValueMemberM{Value: dynamo.Item{
		"document_major_version": n("2"), "document_creation_date": s("2024-01-02"),
		"document_content_type": s("storage+pdf"), "document_file_id": s(uid(70)),
	}}
	return &fixture{rows: map[string][]dynamo.Item{
		"projects": {{"project_id": s(uid(1)), "project_name": s("A"), "foundation_sfid": s("sfid"),
			"project_individual_documents": &types.AttributeValueMemberL{Value: []types.AttributeValue{doc("https://cla-signature-files-dev.s3.amazonaws.com/Group+Name.pdf"), stored}},
			"project_corporate_documents":  &types.AttributeValueMemberL{Value: []types.AttributeValue{doc("https://cla-signature-files-prod.s3.amazonaws.com/Other.pdf")}}}},
		"projects-cla-groups": {{"cla_group_id": s(uid(1)), "project_sfid": s("sfid")}},
		"companies":           {{"company_id": s(uid(9)), "company_external_id": s(companyAccount)}, {"company_id": s(uid(2)), "company_name": s("Example"), "company_external_id": s(companyAccount)}},
		"users": {
			{"user_id": s(uid(4)), "lf_username": s("alice"), "user_github_id": n("42"), "user_github_username": s("Octocat"), "date_created": s("2021-01-02")},
			{"user_id": s(uid(3)), "lf_username": s("alice"), "lf_email": s("A@EXAMPLE.ORG"), "user_github_id": n("43"), "date_created": s("2021-01-01")},
			{"user_id": s(uid(5)), "lf_username": s("alice"), "lf_email": s("unverified@example.org")},
			{"user_id": s(uid(6))},
		},
		"signatures":           {sig(12, 2, "ccla", "2022-01-02"), ccla, auto, ack, unsigned, sig(16, 5, "cla", "2022-01-01"), sig(17, 9, "cla", "2022-01-01"), sig(18, 3, "unknown", "2022-01-01")},
		"approvals":            {entry(21, "2022-03-01", true), entry(22, "2022-01-01", false), entry(23, "2022-02-01", true)},
		"github-orgs":          {{"organization_name": s("name")}, {"organization_name": s("Name"), "organization_installation_id": n("1")}},
		"gitlab-orgs":          {{"organization_id": s(uid(35)), "organization_name": s("old"), "external_gitlab_group_id": n("7"), "enabled": flagValue(false)}, {"organization_id": s(uid(36)), "organization_name": s("current"), "external_gitlab_group_id": n("7")}},
		"cla-manager-requests": {{"request_id": s(uid(32)), "user_id": s("missing"), "company_id": s(uid(2)), "project_id": s(uid(1))}},
		"events":               {{"event_id": s(uid(31)), "event_type": s("Example"), "event_time_epoch": n("1683456789"), "event_project_sfid": s("absent")}},
	}}
}

func TestSelectionIndependentOfScanOrder(t *testing.T) {
	f := sampleData()
	for range 2 {
		im := New(f, nil, slog.Default(), Options{Stage: "dev", Directory: f})
		im.plan = newSelection(f)
		if err := im.prepare(t.Context(), sources); err != nil {
			t.Fatal(err)
		}
		plan := im.plan
		if plan.candidates[uid(4)].id != uid(3) || plan.candidates[uid(5)].username != "" || plan.candidates[uid(6)].id != "" ||
			plan.cclaAlias[uid(12)] != uid(11) || plan.ackAlias[uid(14)] != uid(13) || plan.approvalAlias[uid(21)] != uid(23) ||
			plan.orgAlias["name"] != "Name" || plan.gitlabAlias[uid(35)] != uid(36) {
			t.Fatal("wrong winner or unverified account accepted")
		}
		for _, rows := range f.rows {
			slices.Reverse(rows)
		}
	}
}

func TestNonpositiveProviderIDs(t *testing.T) {
	for _, id := range []types.AttributeValue{n("0"), s("-1")} {
		f := sampleData()
		user := f.rows["users"][0]
		user["user_github_id"], user["user_gitlab_id"] = id, id
		im := New(f, nil, slog.Default(), Options{Stage: "dev", Directory: f})
		im.plan = newSelection(f)
		if err := im.prepare(t.Context(), sources); err != nil {
			t.Fatal(err)
		}
		choice := im.plan.candidates[uid(4)]
		if choice.id != uid(4) || choice.username != "" || !choice.loginOnly || len(im.plan.ackAlias) != 0 {
			t.Error("invalid provider ID confirmed a username or merged acknowledgements")
		}
	}
}

func TestRejectUnsafeOptions(t *testing.T) {
	for _, opt := range []Options{
		{Stage: "dev", Clean: true, DryRun: true}, {Stage: "dev", UserCheckTTL: 25 * time.Hour}, {Stage: "dev", PrepareUsers: true}, {Stage: "dev", PrepareUsers: true, UserCheckTTL: time.Hour, Clean: true},
		{Stage: "dev", PrepareUsers: true, UserCheckTTL: time.Hour, Limit: 1}, {Stage: "dev", PrepareUsers: true, UserCheckTTL: time.Hour, Tables: []string{"users"}}, {Stage: "dev", DryRun: true, UserCheckTTL: time.Hour}, {Stage: "dev", Clean: true, Tables: []string{"projects"}}, {Stage: "dev", Clean: true, Limit: 1},
		{Stage: "dev", Tables: []string{"events", "events"}}, {Stage: "dev", Limit: -1}, {Stage: "other"}, {Stage: "dev"},
	} {
		if _, err := New(nil, nil, nil, opt).Run(t.Context()); err == nil {
			t.Errorf("accepted %+v", opt)
		}
	}
}

func TestPostgresImport(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_DSN to an empty easycla_test database")
	}
	ctx := t.Context()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = db.SearchPath
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	check := func(sql string, args ...any) {
		t.Helper()
		var ok bool
		if err := pool.QueryRow(ctx, sql, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("failed %s: %v", sql, err)
		}
	}
	check(`SELECT current_database()='easycla_test' AND to_regnamespace('easycla') IS NULL`)
	mg, err := db.NewMigrator(cfg.ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := mg.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err = mg.Up(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := mg.Down(); err != nil {
			t.Error(err)
		}
	}()
	f := sampleData()
	run := func(o Options, failure string) []Report {
		t.Helper()
		if o.Stage == "" {
			o.Stage = "dev"
		}
		o.Directory = f
		reports, err := New(f, pool, slog.New(slog.NewTextHandler(io.Discard, nil)), o).Run(ctx)
		if (failure == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), failure) {
			t.Fatalf("run %+v error=%v want %q", o, err, failure)
		}
		return reports
	}
	run(Options{DryRun: true}, "")
	check("SELECT count(*)=0 FROM import_runs")
	warm := Options{PrepareUsers: true, UserCheckTTL: 24 * time.Hour}
	prepared := run(warm, "")
	if len(prepared) != 1 || prepared[0].Table != "users:checks" || prepared[0].Scanned != 3 || prepared[0].UserChecks.Matched != 2 || prepared[0].UserChecks.Mismatch != 1 {
		t.Fatalf("unexpected preparation report: %+v", prepared)
	}
	check("SELECT count(*)=0 FROM users")
	check("SELECT count(*)=0 FROM import_checkpoints")
	check("SELECT count(*)=0 FROM import_quarantine")
	check("SELECT count(*)=3 FROM import_user_checks")
	f.authError = errors.New("account request")
	if replay := run(warm, ""); replay[0].UserChecks.Reused != 3 {
		t.Fatal("preparation repeated existing checks")
	}
	// The first source row needs a directory call. Model the other two
	// decisions expiring during that call, without sleeping or extending them.
	f.authError = nil
	if _, err := pool.Exec(ctx, `UPDATE import_user_checks SET checked_on=NOW()-INTERVAL '25 hours' WHERE source_id=$1`, uid(4)); err != nil {
		t.Fatal(err)
	}
	f.onAccount = func() {
		if _, err := pool.Exec(ctx, `UPDATE import_user_checks SET checked_on=NOW()-INTERVAL '25 hours'`); err != nil {
			t.Fatal(err)
		}
	}
	retry := run(warm, "")[0].UserChecks
	f.onAccount = nil
	if retry.Reused != 2 || retry.Matched != 2 || retry.Mismatch != 1 {
		t.Fatalf("slow lookup delayed cache checks: %+v", retry)
	}
	check(`SELECT count(*)=2 FROM import_user_checks WHERE checked_on < NOW()-INTERVAL '24 hours'`)
	if retry := run(warm, "")[0].UserChecks; retry.Reused != 1 {
		t.Fatalf("expired decisions reused on next run: %+v", retry)
	}
	f.authError = errors.New("account request")
	// Prechecked signers cannot bypass a live check for a manager.
	run(Options{Clean: true, UserCheckTTL: 24 * time.Hour}, "account request")
	f.authError = nil
	firstWarm := run(Options{Clean: true, UserCheckTTL: 24 * time.Hour}, "")
	if firstWarm[2].UserChecks.Reused != 3 {
		t.Error("expected prechecked signers on clean run")
	}
	check("SELECT count(*)=1 FROM ccla_managers")
	check("SELECT count(*)=2 FROM signatures")
	check("SELECT NOT first_manager_requires_support FROM cclas WHERE id=$1", uid(11))
	recheck := Options{UserCheckTTL: 24 * time.Hour}
	ccla := f.rows["signatures"][1]
	original := ccla["signature_acl"]
	ccla["signature_acl"] = &types.AttributeValueMemberL{Value: []types.AttributeValue{s("missing"), s("other")}}
	run(recheck, "")
	check("SELECT first_manager_requires_support FROM cclas WHERE id=$1", uid(11))
	check("SELECT count(*)=0 FROM ccla_managers")
	check("SELECT count(*)=1 FROM import_quarantine WHERE source_id=$1 AND warning AND reason='manager has no LF account'", uid(11))
	if replay := run(recheck, ""); replay[4].Changes["cclas"] != (Changes{}) {
		t.Errorf("unchanged CCLA updated on replay: %+v", replay[4].Changes)
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	report, err := Verify(ctx, conn.Conn(), f, "dev", nil)
	conn.Release()
	if err != nil || len(report.Differences) != 0 {
		t.Fatalf("unconfirmed managers: %+v, %v", report, err)
	}
	ccla["signature_acl"] = original
	run(recheck, "")
	check("SELECT NOT first_manager_requires_support FROM cclas WHERE id=$1", uid(11))
	check("SELECT count(*)=1 FROM ccla_managers")

	f.rows["users"][0]["user_github_id"] = n("0")
	f.rows["users"][0]["user_gitlab_id"] = s("-1")
	f.rows["users"][1]["user_github_id"] = n("0")
	// A previous import accepted a matching handle even with a zero ID.
	old := sha256.Sum256(fmt.Appendf(nil, `["v1","dev","%s","alice","0","Octocat",""]`, uid(4)))
	if _, err := pool.Exec(ctx, "UPDATE import_user_checks SET input_hash=$1 WHERE source_id=$2", old[:], uid(4)); err != nil {
		t.Fatal(err)
	}
	corrected := run(Options{UserCheckTTL: 24 * time.Hour}, "")
	if checks := corrected[2].UserChecks; checks.Reused != 1 || checks.Matched != 1 || checks.Mismatch != 2 {
		t.Fatalf("invalid ID reused a handle match or defeated verified email: %+v", checks)
	}
	check("SELECT count(*)=0 FROM user_identities")
	check("SELECT count(*)=3 FROM import_quarantine WHERE warning AND reason IN ('github account id is not positive','gitlab account id is not positive')")
	check("SELECT count(*)=1 FROM import_quarantine WHERE warning AND reason='acknowledgement has a GitHub login without an account id'")
	check(`SELECT count(*)=2 AND count(u.username)=1 AND bool_or(u.id=$1 AND u.username='alice')
 FROM signatures s JOIN users u ON u.id=s.user_id WHERE s.kind='acknowledgement' AND s.approved`, uid(3))

	// Restore the empty targets for the checkpoint tests.
	fresh := sampleData()
	f.rows = map[string][]dynamo.Item{}
	run(Options{Clean: true}, "")
	f.rows = fresh.rows
	check("SELECT count(*)=0 FROM import_user_checks")
	f.interrupt = "companies"
	partial := Options{Tables: []string{"companies"}}
	run(partial, "interrupted")
	f.interrupt = ""
	check(`SELECT scanned=1 AND quarantined=1 AND last_key IS NOT NULL FROM import_checkpoints WHERE source_table='dev/companies'`)
	run(Options{Tables: partial.Tables, Limit: 1}, "without --limit")
	resumed := run(partial, "")
	if len(resumed) != 1 || !resumed[0].Resumed || resumed[0].Scanned != 2 || resumed[0].Skipped != 1 || resumed[0].Changes["signing_entities"].Inserted != 1 {
		t.Fatalf("resume: %+v", resumed)
	}
	check(`SELECT count(*)=1 FROM import_quarantine WHERE source_table='dev/companies'`)
	f.unavailable = "events"
	run(Options{Clean: true}, "unavailable")
	f.unavailable = ""
	f.authError = errors.New("directory unavailable")
	run(Options{Clean: true}, "directory unavailable")
	f.authError = nil
	f.projectError = errors.New("mapping unavailable")
	run(Options{Clean: true}, "mapping unavailable")
	f.projectError = nil
	f.orgError = errors.New("member-service unavailable")
	run(Options{Clean: true}, "member-service unavailable")
	f.orgError = nil
	check(`SELECT count(*)=1 AND bool_and(b2b_org_uid=$1) FROM signing_entities`, companyAccount)
	t.Run("verify imported values", func(t *testing.T) { testImportedValues(t, pool) })
	f.orgCalls = 0
	first := run(Options{Clean: true}, "")
	if f.orgCalls != 1 {
		t.Errorf("expected one preflight lookup reused during import, got %d", f.orgCalls)
	}
	if len(first) != len(sources) {
		t.Fatalf("wrong pass count %d", len(first))
	}
	for i, r := range first {
		if r.Accepted+r.Skipped+r.OtherPass != r.Scanned {
			t.Errorf("unbalanced source counts: %+v", r)
		}
		for table := range r.Changes {
			if !slices.Contains(sources[i].Targets, table) {
				t.Fatalf("counts leaked across passes: %+v", r)
			}
		}
	}
	check(`SELECT count(*)=1 AND bool_and(id=$1) FROM cclas`, uid(11))
	check(`SELECT count(*)=3 AND count(storage_key)=2 AND bool_or(storage_key='Group Name.pdf')
 AND bool_or(storage_key=$1 AND file_id=$1) FROM cla_group_documents`, uid(70))
	check(`SELECT count(*)=1 FROM import_quarantine WHERE warning AND reason='document URL outside the stage bucket or invalid'`)
	check(`SELECT count(*)=1 AND bool_and(username='alice') FROM ccla_managers`)
	check(`SELECT count(*)=0 FROM ccla_manager_requests`)
	check(`SELECT count(*)=2 AND count(username)=1 FROM users`)
	check(`SELECT count(*)=2 AND bool_and(user_id=$1 AND proven_on IS NULL) FROM user_identities`, uid(3))
	check(`SELECT count(*)=2 FROM signatures`)
	check(`SELECT user_id=$1 AND ccla_id=$2 AND signed_document_key IS NULL FROM signatures WHERE id=$3`, uid(3), uid(11), uid(13))
	check(`SELECT signed_document_key=$1 FROM signatures WHERE id=$2`, "contract-group/"+uid(1)+"/icla/"+uid(5)+"/"+uid(16)+".pdf", uid(16))
	check(`SELECT signed_document_key=$1 FROM cclas WHERE id=$2`, "contract-group/"+uid(1)+"/ccla/"+uid(2)+"/"+uid(11)+".pdf", uid(11))
	check(`SELECT count(*)=3 AND count(*) FILTER(WHERE active)=2 AND bool_and(active) FILTER(WHERE id=$1) AND NOT bool_or(active) FILTER(WHERE id=$2) FROM approval_list_entries`, uid(23), uid(22))
	check(`SELECT count(*)=5 FROM import_quarantine WHERE source_table LIKE 'dev/signatures:%' AND NOT warning`)
	check(`SELECT project_uid=$1 FROM cla_group_projects`, uid(50))
	check(`SELECT count(*)=1 AND bool_and(name='Name') FROM github_organizations`)
	check(`SELECT count(*)=1 AND bool_and(name='current') FROM gitlab_groups`)
	check(`SELECT count(*)=13 AND bool_and(finished_on IS NOT NULL AND report IS NOT NULL) FROM import_checkpoints`)
	for _, rows := range f.rows {
		slices.Reverse(rows)
	}
	for _, r := range run(Options{}, "") {
		for name, c := range r.Changes {
			if c != (Changes{}) {
				t.Errorf("%s replay changed %s: %+v", r.Table, name, c)
			}
		}
	}
	testVerificationAndSetStaleKey(t, pool, f)
	// Replaying an older import clears stale links without dropping the agreement.
	f.noOrg = true
	replay := run(Options{}, "")
	if replay[3].Warnings != 1 || replay[3].Accepted != 1 || replay[3].Reasons["company has no verified b2b_org"] != 1 {
		t.Errorf("missing company warning: %+v", replay[3])
	}
	check(`SELECT count(*)=1 FROM import_quarantine WHERE source_table='dev/companies' AND warning AND source_id=$1`, uid(2))
	check(`SELECT e.b2b_org_uid IS NULL AND e.legacy_external_id=$1 AND s.signed_document_key IS NULL
	       FROM signing_entities e JOIN cclas c ON e.id=c.signing_entity_id JOIN signatures s ON s.ccla_id=c.id
	       WHERE e.id=$2 AND c.id=$3 AND s.id=$4`, companyAccount, uid(2), uid(11), uid(13))
	f.noOrg = false
	f.rows["companies"][1]["company_name"] = s("Repaired")
	f.rows["companies"][0]["company_name"] = s("Updated")
	delta := run(partial, "")
	if delta[0].Changes["signing_entities"] != (Changes{Inserted: 1, Updated: 1}) {
		t.Errorf("delta %+v", delta)
	}
	check(`SELECT count(*)=0 FROM import_quarantine WHERE source_table='dev/companies'`)
	check(`SELECT count(*)=2 AND bool_and(b2b_org_uid=$1) FROM signing_entities`, companyAccount)
	reuse := Options{Tables: []string{"users"}, UserCheckTTL: time.Hour}
	run(reuse, "")
	check(`SELECT count(*)=3 AND count(*) FILTER(WHERE verdict='matched')=2 FROM import_user_checks`)
	f.authError = errors.New("fresh check")
	run(reuse, "")
	run(Options{Tables: reuse.Tables}, "fresh check")
	changed := f.rows["users"][1]
	changed["user_emails"] = s("changed@example.org")
	run(reuse, "fresh check")
	delete(changed, "user_emails")
	if _, err := pool.Exec(ctx, `UPDATE import_user_checks SET checked_on=NOW()-INTERVAL '2 hours'`); err != nil {
		t.Fatal(err)
	}
	run(reuse, "fresh check")
	f.authError = nil
	for _, row := range f.rows["users"] {
		switch uuidStr(row, "user_id") {
		case uid(3):
			delete(row, "user_github_id")
		case uid(5):
			delete(row, "lf_email")
		}
	}
	delta = run(Options{Tables: []string{"users"}}, "")
	if delta[0].Changes["user_identities"].Deleted != 1 || delta[0].Changes["user_emails"].Deleted != 1 {
		t.Errorf("obsolete identity: %+v", delta)
	}
	check("SELECT count(*)=1 AND bool_and(external_id=42) FROM user_identities")
	check("SELECT count(*)=1 FROM user_emails")
	f.rows["approvals"] = append(f.rows["approvals"], dynamo.Item{
		"approval_id": s(uid(24)), "signature_id": s(uid(11)), "approval_name": s("example.org"), "approval_criteria": s("domain"), "active": flagValue(true),
	})
	for _, row := range f.rows["signatures"] {
		if uuidStr(row, "signature_id") == uid(11) {
			delete(row, "signature_acl")
		}
	}
	run(Options{Tables: []string{"signatures:ccla", "approvals"}}, "")
	check("SELECT count(*)=0 FROM ccla_managers")
	check("SELECT NOT first_manager_requires_support FROM cclas WHERE id=$1", uid(11))
	check("SELECT count(*)=1 AND bool_and(id=$1 AND active) FROM approval_list_entries WHERE criteria='email_domain'", uid(24))
	for _, i := range []int{40, 41} {
		f.rows["signatures"] = append(f.rows["signatures"], dynamo.Item{
			"signature_id": s(uid(i)), "signature_type": s("ccla"), "signature_reference_id": s(uid(99)), "signature_project_id": s(uid(1)),
			"signature_signed": flagValue(true), "signature_approved": flagValue(true), "email_whitelist": s("repeated@example.org"), "signature_acl": s("alice"),
		})
		f.rows["approvals"] = append(f.rows["approvals"], dynamo.Item{
			"approval_id": s(uid(100 + i)), "signature_id": s(uid(i)), "approval_name": s("repeated@example.org"), "approval_criteria": s("email"), "active": flagValue(true),
		})
	}
	for range 2 {
		missing := run(Options{Tables: []string{"signatures:ccla", "approvals"}}, "")
		if missing[0].Reasons["signing entity not in Postgres"] != 2 || missing[1].Reasons["CCLA not in Postgres"] != 2 {
			t.Errorf("duplicate points to another missing row: %+v", missing)
		}
	}
	check("SELECT count(*)=0 FROM ccla_managers")
	check("SELECT count(*)=0 FROM approval_list_entries WHERE value='repeated@example.org'")
	run(Options{Stage: "prod", Clean: true}, "different source stage")
	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lock.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext(current_database()),hashtext('easycla.import'))`); err != nil {
		t.Fatal(err)
	}
	run(Options{}, "another EasyCLA import")
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE import_control SET cutover_on=NOW()`); err != nil {
		t.Fatal(err)
	}
	run(Options{Clean: true}, "cut over")
	check("SELECT count(*)=2 FROM signatures")
}

func TestReferenceAndLoginWarnings(t *testing.T) {
	b := newBatch("test")
	b.plan.groups = map[string]bool{}
	it := dynamo.Item{"repository_id": s(uid(10)), "repository_type": s("github"), "repository_name": s("repo"), "repository_organization_name": s("org"), "repository_project_id": s(uid(9))}
	if err := convertRepository(t.Context(), b, it); err != nil || len(b.writes) != 1 || b.writes[0].args[1] != nil || len(b.quarantine) != 1 || !b.quarantine[0].warning {
		t.Fatalf("missing optional group: %v %+v", err, b.quarantine)
	}
	b = newBatch("test")
	b.plan.candidates[uid(4)] = userChoice{id: uid(4), loginOnly: true}
	it = dynamo.Item{"signature_id": s(uid(30)), "signature_project_id": s(uid(1)), "signature_reference_id": s(uid(4)),
		"signature_type": s("cla"), "signature_signed": s("true"), "signature_approved": s("true"), "signature_user_ccla_company_id": s(uid(2))}
	if err := convertUserSignature(t.Context(), b, it); err != nil || len(b.writes) != 1 || b.writes[0].args[11] != true || len(b.quarantine) != 1 || !b.quarantine[0].warning || !strings.Contains(b.quarantine[0].reason, "GitHub login") {
		t.Fatalf("missing approval evidence: %v %+v", err, b.quarantine)
	}
}

func TestRecheckBeforeAttachingUsername(t *testing.T) {
	f := sampleData()
	im := New(f, nil, slog.Default(), Options{Stage: "dev", Directory: f})
	im.plan = newSelection(f)
	if err := im.prepare(t.Context(), sources); err != nil {
		t.Fatal(err)
	}
	it := f.rows["users"][1]
	it["lf_email"] = s("changed@example.org")
	b := &batch{plan: im.plan}
	if err := convertUser(t.Context(), b, it); err == nil || len(b.writes) != 0 {
		t.Fatal("attached username using stale evidence")
	}
}

func TestSignatureArrivesDuringLiveScan(t *testing.T) {
	f := sampleData()
	im := New(f, nil, slog.Default(), Options{Stage: "dev", Directory: f})
	im.plan = newSelection(f)
	if err := im.prepare(t.Context(), sources); err != nil {
		t.Fatal(err)
	}
	late := dynamo.Item{"signature_id": s(uid(95)), "signature_signed": flagValue(true), "signature_type": s("cla"), "signature_project_id": s(uid(1)), "signature_reference_id": s(uid(5))}
	f.rows["signatures"] = append(f.rows["signatures"], late)
	convert := func() *batch {
		b := &batch{plan: im.plan}
		if err := convertUserSignature(t.Context(), b, late); err != nil {
			t.Fatal(err)
		}
		return b
	}
	for i := range 2 {
		b := convert()
		if len(b.writes) != 0 || len(b.quarantine) != 1 || !strings.Contains(b.quarantine[0].reason, "after selection") {
			t.Fatalf("drift %d: %+v", i, b.quarantine)
		}
		im.plan = newSelection(f)
		if err := im.prepare(t.Context(), sources); err != nil {
			t.Fatal(err)
		}
		if b := convert(); len(b.writes) != 1 || b.writes[0].id != uid(95) {
			t.Error("stable row not recovered")
		}
		late["signature_reference_id"] = s(uid(3))
	}
	ccla := f.rows["signatures"][1]
	ccla["email_whitelist"] = &types.AttributeValueMemberSS{Value: []string{"b", "a"}}
	h := signatureEvidence(ccla)
	ccla["email_whitelist"] = &types.AttributeValueMemberSS{Value: []string{"a", "b"}}
	if h != signatureEvidence(ccla) {
		t.Error("set order changed signature evidence")
	}
}
