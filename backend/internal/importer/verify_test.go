// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/diagnostic"
)

func testVerificationAndSetStaleKey(t *testing.T, pool *pgxpool.Pool, f *fixture) {
	t.Helper()
	ctx := t.Context()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()

	docs := map[string]bool{
		"Group Name.pdf": true,
		uid(70):          true,
		"contract-group/" + uid(1) + "/ccla/" + uid(2) + "/" + uid(11) + ".pdf": true,
		"contract-group/" + uid(1) + "/icla/" + uid(5) + "/" + uid(16) + ".pdf": true,
	}
	verify := func(source *fixture, inventory map[string]bool) *Verification {
		t.Helper()
		report, err := Verify(ctx, conn.Conn(), source, "dev", &VerificationInputs{DocumentKeys: inventory})
		if err != nil {
			t.Fatal(err)
		}
		return report
	}
	v := verify(f, docs)
	if len(v.Differences) != 0 || len(v.Passes) != len(sources) || len(v.Tables) != len(cleanOrder) || v.Tables["signatures"] != 2 ||
		v.CoveragePairs != 2 || v.ActiveApprovals != 2 || v.SignatureFields < 65 || v.GroupDocumentKeys != 2 || v.UnlinkedDocuments != 1 || v.DocumentKeys != 2 || !v.InventoryChecked ||
		v.Passes["signatures:user"].Scanned != 6 || v.Passes["signatures:ccla"].Scanned != 2 {
		t.Fatalf("unexpected verification: %+v", v)
	}
	if p := verify(f, nil); p.InventoryChecked || len(p.Differences) != 0 {
		t.Errorf("no inventory: %+v", p)
	}
	if _, err := Verify(ctx, conn.Conn(), f, "prod", nil); err == nil || !strings.Contains(diagnostic.Safe(err, "unknown").Error(), "complete import") {
		t.Fatal("verified wrong stage")
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext(current_database()),hashtext('easycla.import'))`); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
	}
	_, err = Verify(ctx, conn.Conn(), f, "dev", nil)
	if rollback := tx.Rollback(ctx); rollback != nil {
		t.Fatal(rollback)
	}
	if err == nil || !strings.Contains(diagnostic.Safe(err, "unknown").Error(), "running") {
		t.Fatalf("concurrent import: %v", err)
	}
	sent := sampleData()
	sent.rows["signatures"][4]["user_docusign_raw_xml"] = s(docuSignAnswer("Sent"))
	if p := verify(sent, nil); p.Differences["signatures:user: unexplained exclusion"] != 1 {
		t.Errorf("changed envelope status went unnoticed: %+v", p.Differences)
	}
	changed := sampleData()
	changed.rows["companies"][1]["company_external_id"] = s("different")
	changed.rows["companies"][1]["is_sanctioned"] = flagValue(true)
	changed.rows["events"][0]["event_id"] = s(uid(90))
	changed.rows["signatures"][5]["user_email"] = s("private@example.org")
	changed.rows["signatures"][5]["signature_approved"] = flagValue(false)
	changed.rows["signatures"][1]["email_whitelist"] = s("new@example.org")
	delete(changed.rows["signatures"][1], "signature_acl")
	changed.rows["signatures"][4]["signature_signed"] = flagValue(true)
	v = verify(changed, map[string]bool{})
	for name, n := range map[string]int64{
		"companies: sanctions flag":                        1,
		"companies: changed external id":                   1,
		"events: target missing from source":               1,
		"events: expected exactly one target or exclusion": 1,
		"signatures:user: field signer_email":              1,
		"signatures:user: field approved":                  1,
		"signatures:user: unexplained exclusion":           1,
		"unexpected approved signer and CLA Group":         1,
		"missing active approval":                          1,
		"unexpected active approval":                       1,
		"unexpected manager":                               1,
		"group PDF missing from inventory":                 2,
		"signed PDF missing from inventory":                2,
	} {
		if v.Differences[name] != n {
			t.Errorf("expected %s=%d, got %v", name, n, v.Differences)
		}
	}
	data, err := json.Marshal(v)
	if err != nil || strings.Contains(string(data), "example.org") || strings.Contains(string(data), uid(5)) {
		t.Error("verification must serialize counts without source identifiers")
	}
	changed.interrupt = "signatures"
	if _, err := Verify(ctx, conn.Conn(), changed, "dev", nil); err == nil {
		t.Fatal("accepted interrupted scan")
	}
	if _, err := pool.Exec(ctx, "UPDATE cclas SET first_manager_requires_support=true WHERE id=$1", uid(11)); err != nil {
		t.Fatal(err)
	}
	if p := verify(f, nil); p.Differences["signatures:ccla: field first_manager_requires_support"] != 1 {
		t.Errorf("incorrect first manager block went undetected: %v", p.Differences)
	}
	if _, err := pool.Exec(ctx, "UPDATE cclas SET first_manager_requires_support=false WHERE id=$1", uid(11)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE user_identities SET external_id=0 WHERE external_id=42`); err != nil {
		t.Fatal(err)
	}
	if p := verify(f, nil); p.Differences["non-positive provider account id"] != 1 {
		t.Errorf("invalid account id went undetected: %v", p.Differences)
	}
	if _, err := pool.Exec(ctx, `UPDATE user_identities SET external_id=42 WHERE external_id=0`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE signatures SET signed_document_key='stale.pdf' WHERE kind='acknowledgement'`); err != nil {
		t.Fatal(err)
	}
	if p := verify(f, docs); p.Differences["signatures:user: field signed_document_key"] != 1 {
		t.Errorf("stale PDF reference went undetected: %v", p.Differences)
	}
}

func TestSignatureValue(t *testing.T) {
	if !sameValue(json.Number("9007199254740993"), int64(9007199254740993)) || sameValue(json.Number("9007199254740993"), int64(9007199254740992)) {
		t.Error("lost provider id precision")
	}
	if !sameValue("2026-03-01T04:05:06.123456+01:00", time.Date(2026, 3, 1, 3, 5, 6, 123456789, time.UTC)) || sameValue(nil, time.Now()) {
		t.Error("timestamps must match at Postgres precision")
	}
}
