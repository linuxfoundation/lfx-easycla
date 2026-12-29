// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"context"
	"strings"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
)

// convertRepository imports a repositories row. A CLA Group that is not in Postgres leaves cla_group_id empty.
func convertRepository(ctx context.Context, b *batch, it dynamo.Item) error {
	id := uuidStr(it, "repository_id")
	if id == "" {
		b.skip(str(it, "repository_id"), "no id", "repository_id is not a UUID")
		return nil
	}
	provider := strings.ToLower(str(it, "repository_type"))
	if provider != "github" && provider != "gitlab" {
		b.skip(id, "unknown provider", provider)
		return nil
	}
	org, name := str(it, "repository_organization_name"), str(it, "repository_name")
	if org == "" || name == "" {
		b.skip(id, "no organization or name", "")
		return nil
	}
	var extID any
	if n, ok := num(it, "repository_external_id"); ok {
		extID = n
	}
	sfid := str(it, "project_sfid")
	if sfid == "" {
		sfid = str(it, "repository_sfdc_id")
	}
	created, createdOK := timeAttr(it, "date_created")
	updated, updatedOK := timeAttr(it, "date_modified")
	uid, err := b.project(ctx, id, "project", sfid)
	if err != nil {
		return err
	}
	b.exec(`INSERT INTO repositories (id, cla_group_id, provider, external_id, organization_name, name, full_path, url, legacy_project_sfid,
	          enabled, is_remote_deleted, was_cla_enforced, note, created_on, updated_on, project_uid)
	        VALUES ($1, (SELECT id FROM cla_groups WHERE id = $2::uuid), $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13,
	          COALESCE($14, NOW()), COALESCE($15, $14, NOW()), $16)
	        ON CONFLICT (id) DO UPDATE SET cla_group_id = EXCLUDED.cla_group_id, provider = EXCLUDED.provider, external_id = EXCLUDED.external_id,
	          organization_name = EXCLUDED.organization_name, name = EXCLUDED.name, full_path = EXCLUDED.full_path, url = EXCLUDED.url,
	          legacy_project_sfid = EXCLUDED.legacy_project_sfid, project_uid=EXCLUDED.project_uid, enabled = EXCLUDED.enabled, is_remote_deleted = EXCLUDED.is_remote_deleted,
	          was_cla_enforced = EXCLUDED.was_cla_enforced, note = EXCLUDED.note, created_on = EXCLUDED.created_on, updated_on = EXCLUDED.updated_on`,
		id, b.optionalGroup(it, "repository_project_id", id), provider, extID, org, name, nullable(str(it, "repository_full_path")),
		nullable(str(it, "repository_url")), nullable(sfid), boolean(it, "enabled", true), boolean(it, "is_remote_deleted", false),
		boolean(it, "was_cla_enforced", false), nullable(str(it, "note")), nullableTime(created, createdOK), nullableTime(updated, updatedOK), uid)
	return nil
}
