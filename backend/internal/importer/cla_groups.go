// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
)

const foundationConflict = "conflicting CLA Group foundations"

// Read the small enrollment index before importing the groups. An empty value
// marks multiple distinct parents, so scan order never decides ownership.
func linkedFoundations(ctx context.Context, source reader) (map[string]string, error) {
	out := map[string]string{}
	fields := []string{"cla_group_id", "project_sfid", "foundation_sfid"}
	err := source.Scan(ctx, "projects-cla-groups", nil, fields, func(page dynamo.Page) error {
		for _, it := range page.Items {
			id, parent := uuidStr(it, "cla_group_id"), str(it, "foundation_sfid")
			if id == "" || parent == "" || str(it, "project_sfid") == "" {
				continue
			}
			if previous, ok := out[id]; ok && previous != parent {
				out[id] = ""
			} else {
				out[id] = parent
			}
		}
		return nil
	})
	return out, err
}

func groupFoundation(it dynamo.Item, links map[string]string) (sfid string, conflict bool) {
	explicit := str(it, "foundation_sfid")
	parent, linked := links[uuidStr(it, "project_id")]
	if explicit != "" {
		return explicit, linked && explicit != parent
	}
	if linked {
		return parent, parent == ""
	}
	return str(it, "project_external_id"), false
}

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
	var links map[string]string
	if b.plan != nil {
		links = b.plan.foundations
	}
	foundation, conflict := groupFoundation(it, links)
	if conflict {
		b.warn(id, foundationConflict, links[id])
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
		issueID := derivedID("cla_group_documents", groupID, claType, "unversioned", strconv.Itoa(position))
		b.warn(issueID.String(), "document skipped without a major version", groupID)
		return nil
	}
	created, createdOK := timeAttr(doc, "document_creation_date")
	id := groupDocumentID(groupID, claType, major, minor, position, created, createdOK)
	if !createdOK {
		b.warn(id, "document without a creation date, id from its position", groupID)
	}
	stage, _, _ := strings.Cut(b.source, "/")
	key := documentStorageKey(stage, doc)
	if key == "" {
		if str(doc, "document_s3_url") == "" {
			b.warn(id, "document has no usable storage reference", groupID)
		} else {
			b.warn(id, "document URL outside the stage bucket or invalid", groupID)
		}
	}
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
		id, groupID, claType, major, minor, nullable(str(doc, "document_name")), nullable(str(doc, "document_content_type")),
		nullable(str(doc, "document_file_id")), nullable(key), nullable(str(doc, "document_author_name")),
		nullable(str(doc, "document_legal_entity_name")), nullable(str(doc, "document_preamble")), tabs, nullableTime(created, createdOK))
	return nil
}

func groupDocumentID(groupID, kind string, major, minor int64, position int, created time.Time, dated bool) string {
	stamp := "position " + strconv.Itoa(position)
	if dated {
		stamp = created.Format(time.RFC3339Nano)
	}
	return derivedID("cla_group_documents", groupID, kind, strconv.FormatInt(major, 10)+"."+strconv.FormatInt(minor, 10), stamp).String()
}

func documentStorageKey(stage string, doc dynamo.Item) string {
	raw := str(doc, "document_s3_url")
	// The legacy signing service uses the file ID verbatim for storage documents without a URL.
	if raw == "" && strings.HasPrefix(str(doc, "document_content_type"), "storage+") {
		return validDocumentKey(str(doc, "document_file_id"))
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	bucket := "cla-signature-files-" + stage
	switch strings.ToLower(u.Host) {
	case bucket + ".s3.amazonaws.com", bucket + ".s3.us-east-1.amazonaws.com", bucket + ".s3-us-east-1.amazonaws.com":
	default:
		return ""
	}
	// Legacy S3 links encode spaces as + and literal plus signs as %2B.
	key, err := url.QueryUnescape(strings.TrimPrefix(u.EscapedPath(), "/"))
	if err != nil {
		return ""
	}
	return validDocumentKey(key)
}

func validDocumentKey(key string) string {
	if !utf8.ValidString(key) || strings.HasPrefix(key, "/") || strings.Contains(key, "://") || strings.ContainsAny(key, "\x00\r\n") {
		return ""
	}
	return key
}
