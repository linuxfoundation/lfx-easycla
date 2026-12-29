// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
)

// convertProject maps a projects row to cla_groups and its document lists to cla_group_documents.
func convertProject(ctx context.Context, b *batch, it dynamo.Item) error {
	id := uuidStr(it, "project_id")
	if id == "" {
		b.skip(str(it, "project_id"), "no id", "project_id is not a UUID")
		return nil
	}
	name := str(it, "project_name")
	if name == "" {
		b.skip(id, "no name", "")
		return nil
	}
	foundation := str(it, "foundation_sfid")
	if foundation == "" {
		foundation = str(it, "project_external_id")
	}
	uid, err := b.project(ctx, id, "foundation", foundation)
	if err != nil {
		return err
	}
	created, createdOK := timeAttr(it, "date_created")
	updated, updatedOK := timeAttr(it, "date_modified")
	b.exec(`INSERT INTO cla_groups (id, name, description, legacy_foundation_sfid, icla_enabled, ccla_enabled, ccla_requires_icla,
	          template_id, note, created_on, updated_on, foundation_project_uid)
	        VALUES ($1, $2, $3, $4, $5, $6, $7, $8::uuid, $9, COALESCE($10, NOW()), COALESCE($11, $10, NOW()), $12)
	        ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name, description = EXCLUDED.description,
	          legacy_foundation_sfid = EXCLUDED.legacy_foundation_sfid, foundation_project_uid = EXCLUDED.foundation_project_uid, icla_enabled = EXCLUDED.icla_enabled,
	          ccla_enabled = EXCLUDED.ccla_enabled, ccla_requires_icla = EXCLUDED.ccla_requires_icla,
	          template_id = EXCLUDED.template_id, note = EXCLUDED.note, created_on = EXCLUDED.created_on, updated_on = EXCLUDED.updated_on`,
		id, name, nullable(str(it, "project_description")), nullable(foundation),
		boolean(it, "project_icla_enabled", true), boolean(it, "project_ccla_enabled", true),
		boolean(it, "project_ccla_requires_icla_signature", false),
		nullable(uuidStr(it, "project_template_id")), nullable(str(it, "note")),
		nullableTime(created, createdOK), nullableTime(updated, updatedOK), uid)
	for claType, attr := range map[string]string{"icla": "project_individual_documents", "ccla": "project_corporate_documents"} {
		for i, doc := range maps(it, attr) {
			if err := convertDocument(b, id, claType, i, doc); err != nil {
				return err
			}
		}
	}
	return nil
}

// convertDocument writes one document; its id is the uuid5 of group, type, version and creation date,
// or of the position in the list when the entry has no readable date, so no two entries share an id.
func convertDocument(b *batch, groupID, claType string, position int, doc dynamo.Item) error {
	major, okMajor := num(doc, "document_major_version")
	minor, _ := num(doc, "document_minor_version")
	if !okMajor {
		b.warn(groupID, "document skipped without a major version", claType+" "+str(doc, "document_name"))
		return nil
	}
	created, createdOK := timeAttr(doc, "document_creation_date")
	createdKey := "position " + strconv.Itoa(position)
	if createdOK {
		createdKey = created.Format("2006-01-02T15:04:05.999999999Z")
	} else {
		b.warn(groupID, "document without a creation date, id from its position", claType+" "+str(doc, "document_name"))
	}
	id := derivedID("cla_group_documents", groupID, claType, strconv.FormatInt(major, 10)+"."+strconv.FormatInt(minor, 10), createdKey)
	var tabs any
	if l, ok := doc["document_tabs"].(*types.AttributeValueMemberL); ok && len(l.Value) > 0 {
		var plain []any
		if err := attributevalue.Unmarshal(l, &plain); err != nil {
			return fmt.Errorf("document tabs of %s: %w", groupID, err)
		}
		raw, _ := json.Marshal(plain)
		tabs = string(raw)
	}
	b.exec(`INSERT INTO cla_group_documents (id, cla_group_id, cla_type, major_version, minor_version, name, content_type, file_id,
	          storage_key, author_name, legal_entity_name, preamble, tabs, created_on, updated_on)
	        VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13::jsonb, COALESCE($14, NOW()), COALESCE($14, NOW()))
	        ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name, content_type = EXCLUDED.content_type, file_id = EXCLUDED.file_id,
	          storage_key = EXCLUDED.storage_key, author_name = EXCLUDED.author_name, legal_entity_name = EXCLUDED.legal_entity_name,
	          preamble = EXCLUDED.preamble, tabs = EXCLUDED.tabs, created_on = EXCLUDED.created_on, updated_on = EXCLUDED.updated_on`,
		id.String(), groupID, claType, major, minor, nullable(str(doc, "document_name")), nullable(str(doc, "document_content_type")),
		nullable(str(doc, "document_file_id")), nullable(str(doc, "document_s3_url")), nullable(str(doc, "document_author_name")),
		nullable(str(doc, "document_legal_entity_name")), nullable(str(doc, "document_preamble")), tabs, nullableTime(created, createdOK))
	return nil
}
