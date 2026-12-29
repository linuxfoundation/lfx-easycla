// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"context"
	"strings"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
)

var criteriaNames = map[string]string{
	"email": "email", "domain": "email_domain", "githubusername": "github_username", "githuborg": "github_org",
	"gitlabusername": "gitlab_username", "gitlaborg": "gitlab_org",
}

// convertApproval imports an approvals row: its id and dates are kept, and it is active only when the CCLA's
// own list carries the value (the CCLA pass ran before). The derived row of the same value, if any, gives way.
func convertApproval(_ context.Context, b *batch, it dynamo.Item) error {
	id := uuidStr(it, "approval_id")
	if id == "" {
		b.skip(str(it, "approval_id"), "no id", "approval_id is not a UUID")
		return nil
	}
	cclaID := uuidStr(it, "signature_id")
	criteria := criteriaNames[strings.ToLower(str(it, "approval_criteria"))]
	value := str(it, "approval_name")
	if cclaID == "" || criteria == "" || value == "" {
		b.skip(id, "no CCLA, criteria or value", str(it, "approval_criteria"))
		return nil
	}
	derived := derivedID("approval_list_entries", cclaID, criteria, strings.ToLower(value)).String()
	added, addedOK := timeAttr(it, "date_added")
	removed, removedOK := timeAttr(it, "date_removed")
	created, createdOK := timeAttr(it, "date_created")
	updated, updatedOK := timeAttr(it, "date_modified")
	b.guarded(id,
		`SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM cclas WHERE id = $1) THEN 'CCLA not in Postgres'
		             WHEN EXISTS (SELECT 1 FROM approval_list_entries WHERE ccla_id = $1 AND criteria = $2 AND lower(value) = lower($3) AND id <> $4 AND id <> $5)
		               THEN 'repeated entry; kept ' || (SELECT id::text FROM approval_list_entries WHERE ccla_id = $1 AND criteria = $2 AND lower(value) = lower($3) AND id <> $4 AND id <> $5 LIMIT 1)
		             ELSE '' END`,
		[]any{cclaID, criteria, value, id, derived},
		`WITH listed AS (
		   SELECT EXISTS (SELECT 1 FROM approval_list_entries e WHERE e.ccla_id = $2::uuid AND e.criteria = $3::text AND lower(e.value) = lower($4::text) AND e.active) AS active
		 ), gone AS (
		   DELETE FROM approval_list_entries WHERE id = $10::uuid AND $10::uuid <> $1::uuid
		 )
		 INSERT INTO approval_list_entries (id, ccla_id, criteria, value, active, added_on, removed_on, note, created_on, updated_on)
		 SELECT $1::uuid, $2::uuid, $3::text, $4::text, listed.active, $5::timestamptz, $6::timestamptz, $7::text, COALESCE($8::timestamptz, NOW()), COALESCE($9::timestamptz, $8::timestamptz, NOW()) FROM listed
		 ON CONFLICT (id) DO UPDATE SET active = EXCLUDED.active, added_on = EXCLUDED.added_on, removed_on = EXCLUDED.removed_on,
		   note = EXCLUDED.note, created_on = EXCLUDED.created_on, updated_on = EXCLUDED.updated_on`,
		id, cclaID, criteria, value, nullableTime(added, addedOK), nullableTime(removed, removedOK), nullable(str(it, "note")),
		nullableTime(created, createdOK), nullableTime(updated, updatedOK), derived)
	return nil
}
