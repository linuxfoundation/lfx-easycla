// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"context"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
)

// convertClaGroupProject maps a projects-cla-groups row to cla_group_projects.
// A row whose CLA Group is missing in Postgres is quarantined instead of failing the page on the foreign key.
func convertClaGroupProject(ctx context.Context, b *batch, it dynamo.Item) error {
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
	uid, err := b.project(ctx, sfid, "project", sfid)
	if err != nil {
		return err
	}
	b.guarded(sfid, `SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM cla_groups WHERE id=$1) THEN 'CLA Group not in Postgres'
    WHEN EXISTS (SELECT 1 FROM cla_group_projects WHERE project_uid=$2 AND legacy_project_sfid IS DISTINCT FROM $3) THEN 'duplicate project mapping'
    ELSE '' END`, []any{groupID, uid, sfid}, `INSERT INTO cla_group_projects (id, cla_group_id, legacy_project_sfid, is_foundation, note, created_on, updated_on, project_uid)
	        VALUES ($1, $2, $3, $4, $5, COALESCE($6, NOW()), COALESCE($7, $6, NOW()), $8)
	        ON CONFLICT (id) DO UPDATE SET cla_group_id = EXCLUDED.cla_group_id, is_foundation = EXCLUDED.is_foundation, project_uid=EXCLUDED.project_uid,
	          note = EXCLUDED.note, created_on = EXCLUDED.created_on, updated_on = EXCLUDED.updated_on`,
		derivedID("cla_group_projects", sfid).String(), groupID, sfid, str(it, "foundation_sfid") == sfid,
		nullable(str(it, "note")), nullableTime(created, createdOK), nullableTime(updated, updatedOK), uid)
	return nil
}
