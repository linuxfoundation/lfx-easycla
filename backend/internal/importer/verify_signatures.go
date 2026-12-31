// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
)

type signatureCheck struct {
	*Verification
	users, groups                  map[string]bool
	entities, merges               map[string]string
	signed                         map[[2]string]bool
	approved                       map[[2]string]string
	managers, invalidManagers      map[[2]string]bool
	approvals                      map[approvalKey]bool
	sourceCoverage, targetCoverage map[[2]string]bool
	companies, acks                map[[2]string][]candidate
	duplicates                     map[string]string
	documents                      map[string]bool
}

type signatureSet struct {
	rows    map[string][]byte
	skipped map[string]rejection
	report  Report
}

func (v *Verification) signatures(ctx context.Context, tx pgx.Tx, source reader, reports map[string]Report, documents map[string]bool, review *envelopeReview) error {
	check := signatureCheck{
		Verification: v, documents: documents, users: map[string]bool{}, groups: map[string]bool{},
		entities: map[string]string{}, merges: map[string]string{},
		signed: map[[2]string]bool{}, approved: map[[2]string]string{},
		managers: map[[2]string]bool{}, invalidManagers: map[[2]string]bool{},
		approvals:      map[approvalKey]bool{},
		sourceCoverage: map[[2]string]bool{}, targetCoverage: map[[2]string]bool{},
		companies: map[[2]string][]candidate{}, acks: map[[2]string][]candidate{}, duplicates: map[string]string{},
	}
	if err := check.load(ctx, tx); err != nil {
		return err
	}
	companies, err := v.destination(ctx, tx, "cclas", reports["signatures:ccla"])
	if err != nil {
		return err
	}
	people, err := v.destination(ctx, tx, "signatures", reports["signatures:user"])
	if err != nil {
		return err
	}
	if err := v.checkEnvelopes(review, companies, people); err != nil {
		return err
	}
	var total int64
	fields := (Source{Table: "signatures"}).fields()
	if err := source.Scan(ctx, "signatures", nil, fields, func(page dynamo.Page) error {
		for _, it := range page.Items {
			total++
			dst := people
			if str(it, "signature_type") == "ccla" {
				dst = companies
			}
			if err := check.compare(dst, it); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for _, dst := range []*signatureSet{companies, people} {
		v.difference(dst.report.Table+": unexpected target", int64(len(dst.rows)))
		v.difference(dst.report.Table+": unexpected exclusion", int64(len(dst.skipped)))
		v.balance(dst.report, total)
	}
	for _, winner := range check.merges {
		if !check.users[winner] {
			v.difference("missing merged signer", 1)
		}
	}
	winners := map[string]string{}
	for k, winner := range choose(check.companies, winners, true) {
		if _, exists := check.entities[k[1]]; exists && check.groups[k[0]] && check.approved[k] != winner {
			v.difference("incorrect approved CCLA", 1)
		}
	}
	choose(check.acks, winners, false)
	for id, winner := range check.duplicates {
		if winner == "" || winners[id] != winner {
			v.difference("wrong duplicate winner", 1)
		}
	}
	v.CoveragePairs = int64(len(check.targetCoverage))
	for k := range check.sourceCoverage {
		if !check.targetCoverage[k] {
			v.difference("missing approved signer and CLA Group", 1)
		}
		delete(check.targetCoverage, k)
	}
	v.difference("unexpected approved signer and CLA Group", int64(len(check.targetCoverage)))
	v.difference("unexpected active approval", int64(len(check.approvals)))
	v.difference("unexpected manager", int64(len(check.managers)))
	return nil
}

func (v *Verification) destination(ctx context.Context, tx pgx.Tx, table string, report Report) (*signatureSet, error) {
	skipped, err := v.exclusions(ctx, tx, report)
	if err != nil {
		return nil, err
	}
	set := &signatureSet{rows: map[string][]byte{}, skipped: skipped, report: report}
	rows, err := tx.Query(ctx, "SELECT id::text,to_jsonb(t) FROM "+pgx.Identifier{"easycla", table}.Sanitize()+" t")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var b []byte
		if err := rows.Scan(&id, &b); err != nil {
			return nil, err
		}
		set.rows[id] = b
	}
	return set, rows.Err()
}

func (s *signatureCheck) load(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT 'user',id::text,'','' FROM easycla.users
 UNION ALL SELECT 'unused',source_id,'','' FROM easycla.import_quarantine
  WHERE source_table=$1||'/users' AND reason='unreferenced user'
 UNION ALL SELECT 'group',id::text,'','' FROM easycla.cla_groups
 UNION ALL SELECT 'entity',id::text,signing_entity_name,'' FROM easycla.signing_entities
 UNION ALL SELECT 'merge',source_id,detail,'' FROM easycla.import_quarantine
  WHERE source_table=$1||'/users' AND reason=$2
 UNION ALL SELECT 'ccla',cla_group_id::text,signing_entity_id::text,CASE WHEN approved THEN id::text ELSE '' END FROM easycla.cclas
 UNION ALL SELECT 'approval',ccla_id::text,criteria,value FROM easycla.approval_list_entries WHERE active
 UNION ALL SELECT 'manager',ccla_id::text,username,'' FROM easycla.ccla_managers
 UNION ALL SELECT 'invalid',source_id,detail,'' FROM easycla.import_quarantine
  WHERE source_table=$1||'/signatures:ccla' AND reason='manager has no LF account'
 UNION ALL SELECT 'covered',user_id::text,cla_group_id::text,'' FROM easycla.signatures WHERE approved`, s.Stage, mergedUser)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, a, b, c string
		if err := rows.Scan(&kind, &a, &b, &c); err != nil {
			return err
		}
		key := [2]string{a, b}
		switch kind {
		case "user":
			s.users[a] = true
		case "unused":
			s.users[a] = false
		case "group":
			s.groups[a] = true
		case "entity":
			s.entities[a] = b
		case "merge":
			s.merges[a] = b
		case "ccla":
			s.signed[key] = true
			if c != "" {
				s.approved[key] = c
			}
		case "approval":
			k := keyFor(a, b, c)
			if s.approvals[k] {
				s.difference("duplicate active approval", 1)
			}
			s.approvals[k] = true
			s.ActiveApprovals++
		case "manager":
			s.managers[key] = true
		case "invalid":
			for _, name := range strings.Split(b, ", ") {
				s.invalidManagers[[2]string{a, name}] = true
			}
		case "covered":
			s.targetCoverage[key] = true
		}
	}
	return rows.Err()
}

func (s *signatureCheck) compare(dst *signatureSet, it dynamo.Item) error {
	p := s.Passes[dst.report.Table]
	p.Scanned++
	c := readSignatureCommon(it)
	raw := str(it, "signature_id")
	id := cmp.Or(c.id, raw)
	b, found := dst.rows[id]
	delete(dst.rows, id)
	reject, excluded := dst.skipped[id]
	if !excluded {
		reject, excluded = dst.skipped[raw]
	}
	delete(dst.skipped, id)
	delete(dst.skipped, raw)
	ref := uuidStr(it, "signature_reference_id")
	user := cmp.Or(s.merges[ref], ref)
	company := uuidStr(it, "signature_user_ccla_company_id")
	kind := str(it, "signature_type")
	ack := kind == "ecla" || kind == "cla" && str(it, "signature_user_ccla_company_id") != ""
	parent := [2]string{c.groupID, company}
	ccla := s.approved[parent]
	signed := boolean(it, "signature_signed", false)
	if active, exists := s.users[ref]; (kind == "cla" || kind == "ecla") && exists && !active {
		s.difference("signer incorrectly marked unreferenced", 1)
	}
	if signed && c.approved && c.id != "" && c.groupID != "" && ref != "" {
		signedOn, _ := c.signedOn.(time.Time)
		switch {
		case kind == "ccla":
			withList := false
			for _, l := range criteriaLists {
				if len(stringList(it, l.attr)) > 0 {
					withList = true
					break
				}
			}
			k := [2]string{c.groupID, ref}
			s.companies[k] = append(s.companies[k], candidate{c.id, withList, signedOn})
		case (kind == "cla" || kind == "ecla") && s.users[user] && s.groups[c.groupID] && (!ack || ccla != ""):
			s.sourceCoverage[[2]string{user, c.groupID}] = true
			if ack {
				k := [2]string{user, ccla}
				s.acks[k] = append(s.acks[k], candidate{c.id, kind == "cla", signedOn})
			}
		}
	}
	if found == excluded {
		s.difference(dst.report.Table+": expected exactly one target or exclusion", 1)
		return nil
	}
	if excluded {
		p.Excluded++
		if reject.reason == "signature added or changed after selection, rerun the import" {
			s.difference(dst.report.Table+": deferred after selection", 1)
			return nil
		}
		ok := false
		switch reject.reason {
		case "unknown signature type":
			ok = kind != "ccla" && kind != "cla" && kind != "ecla"
		case "unsigned", completedUnsigned:
			ok = !signed && reject.reason == unsignedReason(it)
		case "invalid signature id":
			ok = c.id == ""
		case "missing or invalid CLA Group id":
			ok = c.groupID == ""
		case "no user", "no signing entity":
			ok = ref == ""
		case "acknowledgement without a company":
			ok = ack && company == ""
		case "signed twice", "repeated acknowledgement":
			s.duplicates[id] = reject.detail
			ok = (kind == "ccla" && reject.reason == "signed twice") || (ack && reject.reason == "repeated acknowledgement")
		case "CLA Group not in Postgres":
			ok = !s.groups[c.groupID]
		case "signing entity not in Postgres":
			if kind == "ccla" {
				company = ref
			}
			_, exists := s.entities[company]
			ok = !exists
		case "user not in Postgres":
			ok = !s.users[user]
		case "no signed CCLA of the company in the CLA Group":
			ok = ack && !s.signed[parent]
		case "no approved CCLA of the company in the CLA Group":
			ok = ack && s.signed[parent] && ccla == ""
		}
		if !ok {
			s.difference(dst.report.Table+": unexplained exclusion", 1)
		}
		return nil
	}
	p.Matched++
	if !signed || (kind != "ccla" && kind != "cla" && kind != "ecla") {
		s.difference("ineligible signature imported", 1)
	}
	var actual map[string]any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&actual); err != nil {
		return err
	}
	check := func(name string, want any) {
		s.SignatureFields++
		got, exists := actual[name]
		if !exists || !sameValue(got, want) {
			s.difference(dst.report.Table+": field "+name, 1)
		}
	}
	check("id", c.id)
	check("cla_group_id", c.groupID)
	check("approved", c.approved)
	check("document_major_version", c.majorVersion)
	check("document_minor_version", c.minorVersion)
	check("signed_on", c.signedOn)
	check("signer_docusign_name", nullable(str(it, "user_docusign_name")))
	check("docusign_envelope_id", c.envelope)
	check("signing_request_id", nil)
	check("embargo_acked", c.embargo)
	check("invalidated_on", c.invalidatedOn)
	check("invalidated_by", c.invalidatedBy)
	check("invalidation_reason", c.reason)
	check("invalidation_note", c.invNote)
	check("note", c.note)
	check("created_on_is_approximate", c.createdApprox)
	if c.createdOn != nil {
		check("created_on", c.createdOn)
	}
	if c.updatedOn != nil {
		check("updated_on", c.updatedOn)
	} else if c.createdOn != nil {
		check("updated_on", c.createdOn)
	}
	if ack {
		check("signed_document_key", nil)
	} else {
		dir := "icla"
		if kind == "ccla" {
			dir = "ccla"
		}
		key := "contract-group/" + c.groupID + "/" + dir + "/" + ref + "/" + id + ".pdf"
		check("signed_document_key", key)
		s.DocumentKeys++
		if s.documents != nil && !s.documents[key] {
			s.difference("signed PDF missing from inventory", 1)
		}
	}
	if kind == "ccla" {
		check("signing_entity_id", ref)
		check("signing_entity_name", cmp.Or(str(it, "signing_entity_name"), str(it, "signature_reference_name"), s.entities[ref]))
		check("signatory_name", nullable(str(it, "signatory_name")))
		check("auto_create_ecla", boolean(it, "auto_create_ecla", false))
		check("first_manager_requires_support", s.checkLists(it, id))
	} else {
		check("user_id", user)
		if ack {
			check("kind", "acknowledgement")
			check("ccla_id", ccla)
		} else {
			check("kind", "icla")
			check("ccla_id", nil)
		}
		checkSigner(it, check)
	}
	return nil
}

func sameValue(got, want any) bool {
	switch v := want.(type) {
	case time.Time:
		str, _ := got.(string)
		t, err := time.Parse(time.RFC3339Nano, str)
		return err == nil && v.Truncate(time.Microsecond).Equal(t)
	case int64:
		n, ok := got.(json.Number)
		return ok && string(n) == strconv.FormatInt(v, 10)
	default:
		return got == want
	}
}

func checkSigner(it dynamo.Item, check func(string, any)) {
	check("signer_username", nullable(str(it, "user_lf_username")))
	check("signer_name", nullable(str(it, "user_name")))
	check("signer_email", nullable(strings.ToLower(str(it, "user_email"))))
	check("signer_gitlab_username", nullable(str(it, "user_gitlab_username")))
	login := str(it, "user_github_username")
	if !validLogin(login) {
		login = ""
	}
	check("signer_github_username", nullable(login))
	_, github, gitlab := aclEntries(it)
	var githubID any
	if n, ok := num(it, "user_github_id"); ok {
		githubID = n
	} else if n, err := strconv.ParseInt(github, 10, 64); err == nil {
		githubID = n
	}
	check("signer_github_id", githubID)
	via := strings.ToLower(str(it, "signature_return_url_type"))
	switch {
	case github != "":
		via = "github"
	case gitlab != "":
		via = "gitlab"
	case via != "github" && via != "gitlab" && via != "gerrit":
		via = ""
	}
	check("signed_via", nullable(via))
}

func (s *signatureCheck) checkLists(it dynamo.Item, id string) (requiresSupport bool) {
	requiresSupport = hasStoredACL(it)
	names, _, _ := aclEntries(it)
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		k := [2]string{id, name}
		if s.managers[k] == s.invalidManagers[k] {
			s.difference("manager assignment", 1)
		}
		if s.managers[k] {
			requiresSupport = false
		}
		delete(s.managers, k)
	}
	expected := map[approvalKey]bool{}
	for _, l := range criteriaLists {
		for _, value := range stringList(it, l.attr) {
			expected[keyFor(id, l.criteria, value)] = true
		}
	}
	for k := range expected {
		if !s.approvals[k] {
			s.difference("missing active approval", 1)
		}
		delete(s.approvals, k)
	}
	return requiresSupport
}
