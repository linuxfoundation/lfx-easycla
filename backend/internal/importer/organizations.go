// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
)

// jsonAttr returns a map or list attribute as JSON text, nil when absent.
func jsonAttr(it dynamo.Item, name string) (any, error) {
	av, ok := it[name]
	if !ok {
		return nil, nil
	}
	switch av.(type) {
	case *types.AttributeValueMemberM, *types.AttributeValueMemberL:
	default:
		return nil, nil
	}
	var plain any
	if err := attributevalue.Unmarshal(av, &plain); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	raw, _ := json.Marshal(plain)
	return string(raw), nil
}

// convertGitHubOrg imports a github-orgs row. The id is derived from the name in lower case; of two rows that
// differ only by case the enabled one with the installation wins, the other is quarantined by the unique name.
func convertGitHubOrg(ctx context.Context, b *batch, it dynamo.Item) error {
	name := str(it, "organization_name")
	if name == "" {
		b.skip("", "no name", "")
		return nil
	}
	if b.plan != nil && b.plan.orgAlias[name] != "" {
		b.skip(name, "organization name differs only by case", b.plan.orgAlias[name])
		return nil
	}
	id := derivedID("github_organizations", strings.ToLower(name)).String()
	skipCLA, err := jsonAttr(it, "skip_cla")
	if err != nil {
		return err
	}
	coAuthors, err := jsonAttr(it, "enable_co_authors")
	if err != nil {
		return err
	}
	var installation any
	if n, ok := num(it, "organization_installation_id"); ok {
		installation = n
	}
	uid, err := b.project(ctx, id, "project", str(it, "project_sfid"))
	if err != nil {
		return err
	}
	foundation, err := b.project(ctx, id, "foundation", str(it, "organization_sfid"))
	if err != nil {
		return err
	}
	created, createdOK := timeAttr(it, "date_created")
	updated, updatedOK := timeAttr(it, "date_modified")
	enabled := boolean(it, "enabled", true)
	b.guarded(name,
		`SELECT CASE WHEN EXISTS (SELECT 1 FROM github_organizations WHERE id = $1 AND name <> $2 AND enabled AND installation_id IS NOT NULL AND NOT ($3 AND $4::bigint IS NOT NULL))
		               THEN 'name differs only by case from ' || (SELECT name FROM github_organizations WHERE id = $1)
		             ELSE '' END`,
		[]any{id, name, enabled, installation},
		`INSERT INTO github_organizations (id, name, installation_id, legacy_project_sfid, legacy_foundation_sfid, enabled, auto_enabled,
		   auto_enabled_cla_group_id, branch_protection_enabled, skip_cla, enable_co_authors, note, created_on, updated_on, project_uid, foundation_project_uid)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, (SELECT id FROM cla_groups WHERE id = $8::uuid), $9, $10::jsonb, $11::jsonb, $12,
		   COALESCE($13, NOW()), COALESCE($14, $13, NOW()), $15, $16)
		 ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name, installation_id = EXCLUDED.installation_id,
		   legacy_project_sfid = EXCLUDED.legacy_project_sfid, legacy_foundation_sfid = EXCLUDED.legacy_foundation_sfid,
           project_uid=EXCLUDED.project_uid, foundation_project_uid=EXCLUDED.foundation_project_uid,
		   enabled = EXCLUDED.enabled, auto_enabled = EXCLUDED.auto_enabled, auto_enabled_cla_group_id = EXCLUDED.auto_enabled_cla_group_id,
		   branch_protection_enabled = EXCLUDED.branch_protection_enabled, skip_cla = EXCLUDED.skip_cla,
		   enable_co_authors = EXCLUDED.enable_co_authors, note = EXCLUDED.note, created_on = EXCLUDED.created_on, updated_on = EXCLUDED.updated_on`,
		id, name, installation, nullable(str(it, "project_sfid")), nullable(str(it, "organization_sfid")), enabled,
		boolean(it, "auto_enabled", false), b.optionalGroup(it, "auto_enabled_cla_group_id", id), boolean(it, "branch_protection_enabled", false),
		skipCLA, coAuthors, nullable(str(it, "note")), nullableTime(created, createdOK), nullableTime(updated, updatedOK), uid, foundation)
	return nil
}

// convertGitLabGroup imports a gitlab-orgs row. The group's OAuth token is not imported.
func convertGitLabGroup(ctx context.Context, b *batch, it dynamo.Item) error {
	id := uuidStr(it, "organization_id")
	if id == "" {
		b.skip(str(it, "organization_id"), "no id", "organization_id is not a UUID")
		return nil
	}
	name := str(it, "organization_name")
	if name == "" {
		b.skip(id, "no name", "")
		return nil
	}
	if winner := b.plan.gitlabAlias[id]; winner != "" {
		b.skip(id, "repeated GitLab group id", winner)
		return nil
	}
	var extID any
	if n, ok := num(it, "external_gitlab_group_id"); ok {
		extID = n
	}
	uid, err := b.project(ctx, id, "project", str(it, "project_sfid"))
	if err != nil {
		return err
	}
	foundation, err := b.project(ctx, id, "foundation", str(it, "organization_sfid"))
	if err != nil {
		return err
	}
	created, createdOK := timeAttr(it, "date_created")
	updated, updatedOK := timeAttr(it, "date_modified")
	b.guarded(id,
		`SELECT CASE WHEN $2::bigint IS NOT NULL AND EXISTS (SELECT 1 FROM gitlab_groups WHERE external_group_id = $2 AND id <> $1)
		               THEN 'GitLab group id already imported as ' || (SELECT id::text FROM gitlab_groups WHERE external_group_id = $2 AND id <> $1)
		             ELSE '' END`,
		[]any{id, extID},
		`INSERT INTO gitlab_groups (id, external_group_id, name, full_path, url, legacy_project_sfid, legacy_foundation_sfid, enabled, auto_enabled,
		   auto_enabled_cla_group_id, branch_protection_enabled, note, created_on, updated_on, project_uid, foundation_project_uid)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, (SELECT id FROM cla_groups WHERE id = $10::uuid), $11, $12,
		   COALESCE($13, NOW()), COALESCE($14, $13, NOW()), $15, $16)
		 ON CONFLICT (id) DO UPDATE SET external_group_id = EXCLUDED.external_group_id, name = EXCLUDED.name, full_path = EXCLUDED.full_path,
		   url = EXCLUDED.url, legacy_project_sfid = EXCLUDED.legacy_project_sfid, legacy_foundation_sfid = EXCLUDED.legacy_foundation_sfid,
           project_uid=EXCLUDED.project_uid, foundation_project_uid=EXCLUDED.foundation_project_uid,
		   enabled = EXCLUDED.enabled, auto_enabled = EXCLUDED.auto_enabled, auto_enabled_cla_group_id = EXCLUDED.auto_enabled_cla_group_id,
		   branch_protection_enabled = EXCLUDED.branch_protection_enabled, note = EXCLUDED.note,
		   created_on = EXCLUDED.created_on, updated_on = EXCLUDED.updated_on`,
		id, extID, name, nullable(str(it, "organization_full_path")), nullable(str(it, "organization_url")), nullable(str(it, "project_sfid")),
		nullable(str(it, "organization_sfid")), boolean(it, "enabled", true), boolean(it, "auto_enabled", false),
		b.optionalGroup(it, "auto_enabled_cla_group_id", id), boolean(it, "branch_protection_enabled", false), nullable(str(it, "note")),
		nullableTime(created, createdOK), nullableTime(updated, updatedOK), uid, foundation)
	return nil
}

// convertGerrit imports a gerrit-instances row; the LDAP group ids and names stay behind (04 #8).
func convertGerrit(ctx context.Context, b *batch, it dynamo.Item) error {
	id := uuidStr(it, "gerrit_id")
	if id == "" {
		b.skip(str(it, "gerrit_id"), "no id", "gerrit_id is not a UUID")
		return nil
	}
	groupID, name := uuidStr(it, "project_id"), str(it, "gerrit_name")
	if groupID == "" || name == "" {
		b.skip(id, "no CLA Group or name", "")
		return nil
	}
	created, createdOK := timeAttr(it, "date_created")
	updated, updatedOK := timeAttr(it, "date_modified")
	uid, err := b.project(ctx, id, "project", str(it, "project_sfid"))
	if err != nil {
		return err
	}
	b.guarded(id, `SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM cla_groups WHERE id=$1) THEN 'CLA Group not in Postgres' ELSE '' END`, []any{groupID},
		`INSERT INTO gerrit_instances (id, cla_group_id, name, url, legacy_project_sfid, created_on, updated_on, project_uid)
		 VALUES ($1, $2, $3, $4, $5, COALESCE($6, NOW()), COALESCE($7, $6, NOW()), $8)
		 ON CONFLICT (id) DO UPDATE SET cla_group_id = EXCLUDED.cla_group_id, name = EXCLUDED.name, url = EXCLUDED.url,
		   legacy_project_sfid = EXCLUDED.legacy_project_sfid, project_uid=EXCLUDED.project_uid, created_on = EXCLUDED.created_on, updated_on = EXCLUDED.updated_on`,
		id, groupID, name, nullable(str(it, "gerrit_url")), nullable(str(it, "project_sfid")),
		nullableTime(created, createdOK), nullableTime(updated, updatedOK), uid)
	return nil
}
