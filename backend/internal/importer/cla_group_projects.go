// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"context"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
)

// convertClaGroupProject maps a projects-cla-groups row to cla_group_projects.
// The v2 project uid is not looked up yet; the legacy id carries the row until the mapping lookup exists.
// A row whose CLA Group is missing in Postgres is quarantined instead of failing the page on the foreign key.
func convertClaGroupProject(_ context.Context, b *batch, it dynamo.Item) error {
	sfid := str(it, "project_sfid")
	if sfid == "" {
		b.skip(str(it, "cla_group_id"), "no project id", "")
		return nil
	}
	groupID := uuidStr(it, "cla_group_id")
	if groupID == "" {
		b.skip(sfid, "no CLA Group", "")
		return nil
	}
	created, createdOK := timeAttr(it, "date_created")
	updated, updatedOK := timeAttr(it, "date_modified")
	b.execOrSkip(sfid, "CLA Group not in Postgres", `INSERT INTO cla_group_projects (id, cla_group_id, legacy_project_sfid, is_foundation, note, created_on, updated_on)
	        SELECT $1, $2, $3, $4, $5, COALESCE($6, NOW()), COALESCE($7, $6, NOW())
	        WHERE EXISTS (SELECT 1 FROM cla_groups WHERE id = $2)
	        ON CONFLICT (id) DO UPDATE SET cla_group_id = EXCLUDED.cla_group_id, is_foundation = EXCLUDED.is_foundation,
	          note = EXCLUDED.note, created_on = EXCLUDED.created_on, updated_on = EXCLUDED.updated_on`,
		derivedID("cla_group_projects", sfid).String(), groupID, sfid, str(it, "foundation_sfid") == sfid,
		nullable(str(it, "note")), nullableTime(created, createdOK), nullableTime(updated, updatedOK))
	return nil
}
