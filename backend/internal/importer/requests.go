// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"context"
	"strings"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
)

// convertManagerRequest imports a cla-manager-requests row.
func convertManagerRequest(ctx context.Context, b *batch, it dynamo.Item) error {
	id := uuidStr(it, "request_id")
	if id == "" {
		b.skip(str(it, "request_id"), "no id", "request_id is not a UUID")
		return nil
	}
	groupID, entityID := uuidStr(it, "project_id"), uuidStr(it, "company_id")
	username := str(it, "user_id")
	if groupID == "" || entityID == "" || username == "" {
		b.skip(id, "no CLA Group, company or requester", "")
		return nil
	}
	account, err := b.plan.account(ctx, username)
	if err != nil {
		return err
	}
	if account == nil {
		b.skip(id, "requester has no LF account", "")
		return nil
	}
	status := strings.ToLower(str(it, "status"))
	switch status {
	case "pending", "approved", "denied":
	case "":
		status = "pending"
	default:
		b.skip(id, "unknown status", status)
		return nil
	}
	created, createdOK := timeAttr(it, "date_created")
	updated, updatedOK := timeAttr(it, "date_modified")
	b.guarded(id,
		`SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM cla_groups WHERE id = $1) THEN 'CLA Group not in Postgres'
		             WHEN NOT EXISTS (SELECT 1 FROM signing_entities WHERE id = $2) THEN 'signing entity not in Postgres'
		             ELSE '' END`,
		[]any{groupID, entityID},
		`INSERT INTO ccla_manager_requests (id, cla_group_id, signing_entity_id, ccla_id, requester_username, requester_name, requester_email,
		   status, created_on, updated_on)
		 VALUES ($1, $2, $3, (SELECT id FROM cclas WHERE signing_entity_id = $3 AND cla_group_id = $2 AND approved), $4, $5, $6, $7,
		   COALESCE($8, NOW()), COALESCE($9, $8, NOW()))
		 ON CONFLICT (id) DO UPDATE SET cla_group_id = EXCLUDED.cla_group_id, signing_entity_id = EXCLUDED.signing_entity_id,
		   ccla_id = EXCLUDED.ccla_id, requester_username = EXCLUDED.requester_username, requester_name = EXCLUDED.requester_name,
		   requester_email = EXCLUDED.requester_email, status = EXCLUDED.status, created_on = EXCLUDED.created_on, updated_on = EXCLUDED.updated_on`,
		id, groupID, entityID, username, nullable(str(it, "user_name")), nullable(strings.ToLower(str(it, "user_email"))), status,
		nullableTime(created, createdOK), nullableTime(updated, updatedOK))
	return nil
}
