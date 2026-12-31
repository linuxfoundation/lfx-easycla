// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"cmp"
	"context"
	"encoding/xml"
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
)

var (
	envelopeIDRe = regexp.MustCompile(`<EnvelopeID>([^<]+)</EnvelopeID>`)
	pacific      = mustLoad("America/Los_Angeles")
)

func mustLoad(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.FixedZone("PST", -8*3600)
	}
	return loc
}

// signatureCommon holds what CCLA rows and user rows share.
type signatureCommon struct {
	id, groupID                    string
	approved, approvedKnown        bool
	signedOn                       any
	createdOn, updatedOn           any
	createdApprox                  bool
	envelope                       any
	majorVersion, minorVersion     any
	embargo                        any
	invalidatedOn                  any
	invalidatedBy, reason, invNote any
	note                           any
}

func readSignatureCommon(it dynamo.Item) signatureCommon {
	c := signatureCommon{id: uuidStr(it, "signature_id"), groupID: uuidStr(it, "signature_project_id")}
	c.approved, c.approvedKnown = boolAttr(it, "signature_approved")
	// signed_on: the stored one, then DocuSign's (Pacific time when it has no zone), then the creation time
	if t, ok := timeAttr(it, "signed_on"); ok {
		c.signedOn = t
	} else if t, ok := parseTime(str(it, "user_docusign_date_signed"), pacific); ok {
		c.signedOn = t
	} else if t, ok := timeAttr(it, "date_created"); ok {
		c.signedOn = t
	}
	if t, ok := timeAttr(it, "date_created"); ok {
		c.createdOn = t
	} else if t, ok := timeAttr(it, "approx_date_created"); ok {
		c.createdOn, c.createdApprox = t, true
	}
	if t, ok := timeAttr(it, "date_modified"); ok {
		c.updatedOn = t
	}
	if m := envelopeIDRe.FindStringSubmatch(str(it, "user_docusign_raw_xml")); m != nil {
		c.envelope = strings.ToLower(m[1])
	} else {
		c.envelope = nullable(strings.ToLower(str(it, "signature_envelope_id")))
	}
	if n, ok := num(it, "signature_document_major_version"); ok {
		c.majorVersion = n
	}
	if n, ok := num(it, "signature_document_minor_version"); ok {
		c.minorVersion = n
	}
	if v, ok := boolAttr(it, "signature_embargo_acked"); ok {
		c.embargo = v
	}
	if t, ok := timeAttr(it, "date_invalidated"); ok {
		c.invalidatedOn = t
	}
	c.invalidatedBy = nullable(str(it, "invalidated_by"))
	c.reason = nullable(str(it, "invalidation_reason"))
	c.invNote = nullable(str(it, "invalidation_note"))
	note := str(it, "note")
	if note == "" {
		note = str(it, "Note")
	}
	c.note = nullable(note)
	return c
}

// aclEntries splits signature_acl into LF usernames and provider accounts (github:<id>, gitlab:<id>).
func aclEntries(it dynamo.Item) (usernames []string, github, gitlab string) {
	for _, e := range stringList(it, "signature_acl") {
		switch {
		case strings.HasPrefix(e, "github:"):
			github = strings.TrimPrefix(e, "github:")
		case strings.HasPrefix(e, "gitlab:"):
			gitlab = strings.TrimPrefix(e, "gitlab:")
		default:
			usernames = append(usernames, e)
		}
	}
	return
}

// First-manager eligibility uses the stored list, before filtering unusable entries.
func hasStoredACL(it dynamo.Item) bool {
	switch v := it["signature_acl"].(type) {
	case nil, *types.AttributeValueMemberNULL:
		return false
	case *types.AttributeValueMemberSS:
		return len(v.Value) > 0
	case *types.AttributeValueMemberL:
		return len(v.Value) > 0
	case *types.AttributeValueMemberS:
		return v.Value != ""
	default:
		return true
	}
}

// criteriaLists are the approval lists inside a CCLA row and the criteria they map to.
var criteriaLists = []struct{ attr, criteria string }{
	{"email_whitelist", "email"}, {"domain_whitelist", "email_domain"}, {"github_whitelist", "github_username"},
	{"github_org_whitelist", "github_org"}, {"gitlab_username_approval_list", "gitlab_username"},
	{"gitlab_org_approval_list", "gitlab_org"},
}

const completedUnsigned = "unsigned row with a completed DocuSign answer"

// A recipient can finish while the envelope is still Sent. Only the envelope
// status changes the exclusion reason. It never makes an unsigned row signed.
func unsignedReason(it dynamo.Item) string {
	raw := str(it, "user_docusign_raw_xml")
	if raw == "" {
		return "unsigned"
	}
	var answer struct {
		XMLName xml.Name `xml:"DocuSignEnvelopeInformation"`
		Status  []string `xml:"EnvelopeStatus>Status"`
	}
	if err := xml.Unmarshal([]byte(raw), &answer); err == nil && len(answer.Status) == 1 &&
		strings.EqualFold(strings.TrimSpace(answer.Status[0]), "Completed") {
		return completedUnsigned
	}
	return "unsigned"
}

func (b *batch) validSignature(it dynamo.Item, c signatureCommon) bool {
	id := str(it, "signature_id")
	if !boolean(it, "signature_signed", false) {
		b.skip(id, unsignedReason(it), str(it, "signature_type"))
		return false
	}
	if c.id == "" {
		b.skip(id, "invalid signature id", "")
		return false
	}
	// A live writer can add a signer or change the winner after selection.
	// Don't count that as a broken parent or import a second approval.
	if b.plan.signatures != nil && b.plan.signatures[c.id] != signatureEvidence(it) {
		b.skip(c.id, "signature added or changed after selection, rerun the import", "")
		return false
	}
	if c.groupID == "" {
		b.skip(c.id, "missing or invalid CLA Group id", "")
		return false
	}
	return true
}

// convertCCLA imports a signed CCLA row: the CCLA, its CLA Managers and the approval lists it carries.
func convertCCLA(ctx context.Context, b *batch, it dynamo.Item) error {
	if str(it, "signature_type") != "ccla" {
		return nil
	}
	c := readSignatureCommon(it)
	if !b.validSignature(it, c) {
		return nil
	}
	entityID := uuidStr(it, "signature_reference_id")
	if entityID == "" {
		b.skip(c.id, "no signing entity", "")
		return nil
	}
	if !c.approvedKnown {
		b.warn(c.id, "signature_approved missing, imported as not approved", "ccla")
	}
	if winner := b.plan.cclaAlias[c.id]; winner != "" {
		b.skip(c.id, "signed twice", winner)
		return nil
	}
	entityName := str(it, "signing_entity_name")
	if entityName == "" {
		entityName = str(it, "signature_reference_name")
	}
	managers, _, _ := aclEntries(it)
	usernames := make([]string, 0, len(managers))
	var invalid []string
	for _, u := range managers {
		a, err := b.plan.account(ctx, u)
		if err != nil {
			return err
		}
		if a == nil {
			invalid = append(invalid, u)
			continue
		}
		usernames = append(usernames, u)
	}
	b.guarded(c.id,
		`SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM cla_groups WHERE id = $1) THEN 'CLA Group not in Postgres'
		             WHEN NOT EXISTS (SELECT 1 FROM signing_entities WHERE id = $2) THEN 'signing entity not in Postgres'
		             WHEN $4 AND EXISTS (SELECT 1 FROM cclas c WHERE c.signing_entity_id = $2 AND c.cla_group_id = $1 AND c.approved AND c.id <> $3)
		               THEN 'signed twice; current ' || (SELECT c.id::text FROM cclas c WHERE c.signing_entity_id = $2 AND c.cla_group_id = $1 AND c.approved AND c.id <> $3)
		             ELSE '' END`,
		[]any{c.groupID, entityID, c.id, c.approved},
		`INSERT INTO cclas (id, cla_group_id, signing_entity_id, document_major_version, document_minor_version, signed_on,
		   signing_entity_name, signatory_name, signer_docusign_name, docusign_envelope_id, signed_document_key, approved,
		   auto_create_ecla, embargo_acked, invalidated_on, invalidated_by, invalidation_reason, invalidation_note,
		   created_on_is_approximate, note, created_on, updated_on, first_manager_requires_support)
		 VALUES ($1, $2, $3, $4, $5, $6, COALESCE($7, (SELECT signing_entity_name FROM signing_entities WHERE id = $3)), $8, $9, $10, $11, $12,
		   $13, $14, $15, $16, $17, $18, $19, $20, COALESCE($21, NOW()), COALESCE($22, $21, NOW()), $23)
		 ON CONFLICT (id) DO UPDATE SET cla_group_id = EXCLUDED.cla_group_id, signing_entity_id = EXCLUDED.signing_entity_id,
		   document_major_version = EXCLUDED.document_major_version, document_minor_version = EXCLUDED.document_minor_version,
		   signed_on = EXCLUDED.signed_on, signing_entity_name = EXCLUDED.signing_entity_name, signatory_name = EXCLUDED.signatory_name,
		   signer_docusign_name = EXCLUDED.signer_docusign_name, docusign_envelope_id = EXCLUDED.docusign_envelope_id,
		   signed_document_key = EXCLUDED.signed_document_key, approved = EXCLUDED.approved, auto_create_ecla = EXCLUDED.auto_create_ecla,
		   embargo_acked = EXCLUDED.embargo_acked, invalidated_on = EXCLUDED.invalidated_on, invalidated_by = EXCLUDED.invalidated_by,
		   invalidation_reason = EXCLUDED.invalidation_reason, invalidation_note = EXCLUDED.invalidation_note,
		   created_on_is_approximate = EXCLUDED.created_on_is_approximate, note = EXCLUDED.note,
		   created_on = EXCLUDED.created_on, updated_on = EXCLUDED.updated_on,
		   first_manager_requires_support = EXCLUDED.first_manager_requires_support`,
		c.id, c.groupID, entityID, c.majorVersion, c.minorVersion, c.signedOn, nullable(entityName), nullable(str(it, "signatory_name")),
		nullable(str(it, "user_docusign_name")), c.envelope, "contract-group/"+c.groupID+"/ccla/"+entityID+"/"+c.id+".pdf", c.approved,
		boolean(it, "auto_create_ecla", false), c.embargo, c.invalidatedOn, c.invalidatedBy, c.reason, c.invNote,
		c.createdApprox, c.note, c.createdOn, c.updatedOn, len(usernames) == 0 && hasStoredACL(it))

	if len(invalid) > 0 {
		b.warn(c.id, "manager has no LF account", strings.Join(invalid, ", "))
	}
	b.exec(`DELETE FROM ccla_managers WHERE ccla_id = $1 AND username <> ALL($2::text[])`, c.id, usernames)
	for _, u := range usernames {
		b.exec(`INSERT INTO ccla_managers (ccla_id, username) SELECT $1::uuid, $2::text WHERE EXISTS (SELECT 1 FROM cclas WHERE id = $1::uuid)
		        ON CONFLICT (ccla_id, username) DO NOTHING`, c.id, u)
	}

	// A removed historical entry must never become active just because its value was re-added.
	active := []string{}
	var replaced []string
	for _, l := range criteriaLists {
		for _, v := range stringList(it, l.attr) {
			v = strings.ToLower(v)
			k := keyFor(c.id, l.criteria, v)
			derived := derivedID("approval_list_entries", c.id, l.criteria, v).String()
			entry := cmp.Or(b.plan.approvals[k], derived)
			if entry != derived {
				replaced = append(replaced, derived)
			}
			active = append(active, entry)
			b.exec(`INSERT INTO approval_list_entries (id,ccla_id,criteria,value,active)
     SELECT $4::uuid,$1::uuid,$2::text,$3::text,true WHERE EXISTS(SELECT 1 FROM cclas WHERE id=$1::uuid)
     ON CONFLICT (id) DO UPDATE SET active=true WHERE NOT approval_list_entries.active`, c.id, l.criteria, v, entry)
		}
	}
	if len(replaced) > 0 {
		b.exec(`DELETE FROM approval_list_entries WHERE ccla_id=$1 AND id::text=ANY($2::text[])`, c.id, replaced)
	}
	b.exec(`UPDATE approval_list_entries SET active = false WHERE ccla_id=$1 AND active AND id::text <> ALL($2::text[])`, c.id, active)
	return nil
}

// convertUserSignature imports a signed ICLA or employee acknowledgement.
func convertUserSignature(_ context.Context, b *batch, it dynamo.Item) error {
	kind := str(it, "signature_type")
	if kind != "cla" && kind != "ecla" {
		if kind != "ccla" {
			b.skip(str(it, "signature_id"), "unknown signature type", kind)
		}
		return nil
	}
	c := readSignatureCommon(it)
	companyID := uuidStr(it, "signature_user_ccla_company_id")
	if !b.validSignature(it, c) {
		return nil
	}
	userID := uuidStr(it, "signature_reference_id")
	if userID == "" {
		b.skip(c.id, "no user", "")
		return nil
	}
	if !c.approvedKnown {
		b.warn(c.id, "signature_approved missing, imported as not approved", kind)
	}
	target := "icla"
	if kind == "ecla" || str(it, "signature_user_ccla_company_id") != "" {
		target = "acknowledgement"
	}
	if target == "acknowledgement" && companyID == "" {
		b.skip(c.id, "acknowledgement without a company", kind)
		return nil
	}
	if winner := b.plan.ackAlias[c.id]; winner != "" {
		b.skip(c.id, "repeated acknowledgement", winner)
		return nil
	}
	originalID := userID
	choice := b.plan.candidates[userID]
	if target == "acknowledgement" && choice.username == "" && choice.loginOnly {
		b.warn(c.id, "acknowledgement has a GitHub login without an account id", "")
	}
	userID = cmp.Or(choice.id, userID)
	_, githubACL, gitlabACL := aclEntries(it)
	var signedVia any
	switch {
	case githubACL != "":
		signedVia = "github"
	case gitlabACL != "":
		signedVia = "gitlab"
	default:
		if v := strings.ToLower(str(it, "signature_return_url_type")); v == "github" || v == "gitlab" || v == "gerrit" {
			signedVia = v
		}
	}
	var githubID any
	if n, ok := num(it, "user_github_id"); ok {
		githubID = n
	} else if n, err := strconv.ParseInt(githubACL, 10, 64); err == nil {
		githubID = n
	}
	githubLogin := str(it, "user_github_username")
	if githubLogin != "" && !validLogin(githubLogin) {
		b.warn(c.id, "github login is no account name", "")
		githubLogin = ""
	}
	var cclaRef, signedDocumentKey any
	if target == "acknowledgement" {
		cclaRef = companyID
	} else {
		signedDocumentKey = "contract-group/" + c.groupID + "/icla/" + originalID + "/" + c.id + ".pdf"
	}
	b.guarded(c.id,
		`SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM cla_groups WHERE id = $1) THEN 'CLA Group not in Postgres'
		             WHEN NOT EXISTS (SELECT 1 FROM users WHERE id = $2) THEN 'user not in Postgres'
		             WHEN $3::uuid IS NOT NULL AND NOT EXISTS (SELECT 1 FROM signing_entities WHERE id=$3::uuid)
                       THEN 'signing entity not in Postgres'
                     WHEN $3::uuid IS NOT NULL AND NOT EXISTS (SELECT 1 FROM cclas WHERE signing_entity_id=$3::uuid AND cla_group_id=$1)
                       THEN 'no signed CCLA of the company in the CLA Group'
                     WHEN $3::uuid IS NOT NULL AND NOT EXISTS (SELECT 1 FROM cclas WHERE signing_entity_id = $3::uuid AND cla_group_id = $1 AND approved)
		               THEN 'no approved CCLA of the company in the CLA Group'
		             ELSE '' END`,
		[]any{c.groupID, userID, cclaRef},
		`INSERT INTO signatures (id, kind, cla_group_id, ccla_id, user_id, document_major_version, document_minor_version, signed_on, signed_via,
		   docusign_envelope_id, signed_document_key, approved, embargo_acked, signer_username, signer_name, signer_docusign_name, signer_email,
		   signer_github_id, signer_github_username, signer_gitlab_username, invalidated_on, invalidated_by, invalidation_reason,
		   invalidation_note, created_on_is_approximate, note, created_on, updated_on)
		 VALUES ($1, $2, $3, (SELECT id FROM cclas WHERE signing_entity_id = $4::uuid AND cla_group_id = $3 AND approved), $5, $6, $7, $8, $9,
		   $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, COALESCE($27, NOW()), COALESCE($28, $27, NOW()))
		 ON CONFLICT (id) DO UPDATE SET kind = EXCLUDED.kind, cla_group_id = EXCLUDED.cla_group_id, ccla_id = EXCLUDED.ccla_id,
		   user_id = EXCLUDED.user_id, document_major_version = EXCLUDED.document_major_version,
		   document_minor_version = EXCLUDED.document_minor_version, signed_on = EXCLUDED.signed_on, signed_via = EXCLUDED.signed_via,
		   docusign_envelope_id = EXCLUDED.docusign_envelope_id, signed_document_key = EXCLUDED.signed_document_key,
		   approved = EXCLUDED.approved, embargo_acked = EXCLUDED.embargo_acked, signer_username = EXCLUDED.signer_username,
		   signer_name = EXCLUDED.signer_name, signer_docusign_name = EXCLUDED.signer_docusign_name, signer_email = EXCLUDED.signer_email,
		   signer_github_id = EXCLUDED.signer_github_id, signer_github_username = EXCLUDED.signer_github_username,
		   signer_gitlab_username = EXCLUDED.signer_gitlab_username, invalidated_on = EXCLUDED.invalidated_on,
		   invalidated_by = EXCLUDED.invalidated_by, invalidation_reason = EXCLUDED.invalidation_reason,
		   invalidation_note = EXCLUDED.invalidation_note, created_on_is_approximate = EXCLUDED.created_on_is_approximate,
		   note = EXCLUDED.note, created_on = EXCLUDED.created_on, updated_on = EXCLUDED.updated_on`,
		c.id, target, c.groupID, cclaRef, userID, c.majorVersion, c.minorVersion, c.signedOn, signedVia,
		c.envelope, signedDocumentKey, c.approved, c.embargo,
		nullable(str(it, "user_lf_username")), nullable(str(it, "user_name")), nullable(str(it, "user_docusign_name")),
		nullable(strings.ToLower(str(it, "user_email"))), githubID, nullable(githubLogin), nullable(str(it, "user_gitlab_username")),
		c.invalidatedOn, c.invalidatedBy, c.reason, c.invNote, c.createdApprox, c.note, c.createdOn, c.updatedOn)
	return nil
}
