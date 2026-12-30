// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"context"
	"regexp"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
)

// Member-service accepts both forms of a Salesforce Account id.
var salesforceAccountID = regexp.MustCompile(`^001[0-9A-Za-z]{12}([0-9A-Za-z]{3})?$`)

// convertCompany maps a companies row to signing_entities.
func convertCompany(ctx context.Context, b *batch, it dynamo.Item) error {
	id := uuidStr(it, "company_id")
	if id == "" {
		b.skip(str(it, "company_id"), "no id", "company_id is not a UUID")
		return nil
	}
	name := str(it, "company_name")
	if name == "" {
		b.skip(id, "no name", "")
		return nil
	}
	entityName := str(it, "signing_entity_name")
	if entityName == "" {
		entityName = name
	}
	external := str(it, "company_external_id")
	b2b, err := b.plan.resolveOrg(ctx, external)
	if err != nil {
		return err
	}
	if b2b == "" {
		b.warn(id, "company has no verified b2b_org", "")
	}
	created, createdOK := timeAttr(it, "date_created")
	updated, updatedOK := timeAttr(it, "date_modified")
	sanctioned, sanctionedOK := timeAttr(it, "sanctioned_date")
	b.exec(`INSERT INTO signing_entities (id, b2b_org_uid, name, signing_entity_name, is_sanctioned, sanction_origin, sanctioned_on,
	          legacy_external_id, note, created_on, updated_on)
	        VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, COALESCE($10, NOW()), COALESCE($11, $10, NOW()))
	        ON CONFLICT (id) DO UPDATE SET b2b_org_uid = EXCLUDED.b2b_org_uid, name = EXCLUDED.name,
	          signing_entity_name = EXCLUDED.signing_entity_name, is_sanctioned = EXCLUDED.is_sanctioned,
	          sanction_origin = EXCLUDED.sanction_origin, sanctioned_on = EXCLUDED.sanctioned_on,
	          legacy_external_id = EXCLUDED.legacy_external_id, note = EXCLUDED.note,
	          created_on = EXCLUDED.created_on, updated_on = EXCLUDED.updated_on`,
		id, nullable(b2b), name, entityName, boolean(it, "is_sanctioned", false), nullable(str(it, "sanction_origin")),
		nullableTime(sanctioned, sanctionedOK), nullable(external), nullable(str(it, "note")),
		nullableTime(created, createdOK), nullableTime(updated, updatedOK))
	return nil
}
