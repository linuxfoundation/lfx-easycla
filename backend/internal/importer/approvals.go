// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"cmp"
	"context"
	"strings"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
)

var criteriaNames = map[string]string{
	"email": "email", "domain": "email_domain", "githubusername": "github_username", "githuborg": "github_org",
	"gitlabusername": "gitlab_username", "gitlaborg": "gitlab_org",
}

// Preserve removed entries as history. Only the CCLA list can grant approval.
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
	if winner := b.plan.approvalAlias[id]; winner != "" {
		b.skip(id, "repeated active entry", winner)
		return nil
	}
	cclaID = cmp.Or(b.plan.cclaAlias[cclaID], cclaID)
	key := keyFor(cclaID, criteria, value)
	active := boolean(it, "active", false) && b.plan.listed[key]
	if !active && boolean(it, "active", false) {
		b.warn(id, "active entry absent from CCLA list", "")
	}
	added, addedOK := timeAttr(it, "date_added")
	removed, removedOK := timeAttr(it, "date_removed")
	created, createdOK := timeAttr(it, "date_created")
	updated, updatedOK := timeAttr(it, "date_modified")
	b.guarded(id, `SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM cclas WHERE id=$1) THEN 'CCLA not in Postgres' ELSE '' END`,
		[]any{cclaID},
		`INSERT INTO approval_list_entries (id,ccla_id,criteria,value,active,added_on,removed_on,note,created_on,updated_on)
    VALUES ($1,$2,$3,$4,$5,$6,$7,$8,COALESCE($9,NOW()),COALESCE($10,$9,NOW()))
    ON CONFLICT (id) DO UPDATE SET ccla_id=EXCLUDED.ccla_id,criteria=EXCLUDED.criteria,value=EXCLUDED.value,
      active=EXCLUDED.active,added_on=EXCLUDED.added_on,removed_on=EXCLUDED.removed_on,note=EXCLUDED.note,
      created_on=EXCLUDED.created_on,updated_on=EXCLUDED.updated_on`,
		id, cclaID, criteria, value, active, nullableTime(added, addedOK), nullableTime(removed, removedOK), nullable(str(it, "note")),
		nullableTime(created, createdOK), nullableTime(updated, updatedOK))
	return nil
}
