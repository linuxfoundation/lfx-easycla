// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package importer

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	gomaps "maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/diagnostic"
	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
)

// Verification holds aggregate results for a complete import.
type Verification struct {
	RunID             string                `json:"run_id"`
	Stage             string                `json:"stage"`
	Mode              string                `json:"mode"`
	Started           time.Time             `json:"import_started"`
	Finished          time.Time             `json:"import_finished"`
	Passes            map[string]*PassCheck `json:"passes"`
	Tables            map[string]int64      `json:"target_rows"`
	GitHubOnly        int64                 `json:"github_only_matches"`
	SignatureFields   int64                 `json:"signature_fields_compared"`
	CoveragePairs     int64                 `json:"approved_user_group_pairs"`
	UnlinkedCompanies int64                 `json:"unlinked_companies"`
	ActiveApprovals   int64                 `json:"active_approvals"`
	DocumentKeys      int64                 `json:"signed_document_keys"`
	GroupDocumentKeys int64                 `json:"group_document_keys"`
	UnlinkedDocuments int64                 `json:"group_documents_without_key"`
	InventoryChecked  bool                  `json:"document_inventory_checked"`
	EnvelopeReview    *EnvelopeSummary      `json:"envelope_review,omitempty"`
	Differences       map[string]int64      `json:"differences"`
}

type PassCheck struct {
	Scanned  int64   `json:"source_rows"`
	Matched  int64   `json:"matched"`
	Excluded int64   `json:"excluded"`
	Warnings int64   `json:"warnings"`
	Changes  Changes `json:"changes"`
}

func (v *Verification) difference(name string, count int64) {
	if count > 0 {
		v.Differences[name] += count
	}
}

// Verify compares the source with a read-only snapshot of the latest full import.
func Verify(ctx context.Context, conn *pgx.Conn, source reader, stage string, inputs *VerificationInputs) (*Verification, error) {
	if stage != "dev" && stage != "prod" {
		return nil, diagnostic.Message("invalid source stage")
	}
	if inputs == nil {
		inputs = &VerificationInputs{}
	}
	review, err := readEnvelopeReview(inputs.EnvelopeReview, stage)
	if err != nil {
		return nil, err
	}
	documents := inputs.DocumentKeys
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var locked bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock_shared(hashtext(current_database()),hashtext('easycla.import'))`).Scan(&locked); err != nil {
		return nil, err
	}
	if !locked {
		return nil, diagnostic.Message("another EasyCLA import is running")
	}
	result := &Verification{Stage: stage, Passes: map[string]*PassCheck{}, Tables: map[string]int64{}, InventoryChecked: documents != nil, Differences: map[string]int64{}}
	reports, err := result.history(ctx, tx)
	if err != nil {
		return nil, err
	}
	for _, name := range cleanOrder {
		var count int64
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM "+pgx.Identifier{"easycla", name}.Sanitize()).Scan(&count); err != nil {
			return nil, err
		}
		result.Tables[name] = count
	}
	var proven, invalid int64
	if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE proven_on IS NOT NULL), count(*) FILTER (WHERE external_id <= 0)
 FROM easycla.user_identities`).Scan(&proven, &invalid); err != nil {
		return nil, err
	}
	result.difference("provider identities marked proven during import", proven)
	result.difference("non-positive provider account id", invalid)
	result.difference("unexpected signing requests", result.Tables["signing_requests"])
	if err := result.users(ctx, tx, source, reports["users"]); err != nil {
		return nil, fmt.Errorf("check users: %w", err)
	}
	for _, spec := range keyChecks {
		if err := result.keys(ctx, tx, source, spec, reports[spec.pass], documents); err != nil {
			return nil, fmt.Errorf("check %s: %w", spec.pass, err)
		}
	}
	if err := result.signatures(ctx, tx, source, reports, documents, review); err != nil {
		return nil, fmt.Errorf("check signatures: %w", err)
	}
	return result, nil
}

func (v *Verification) history(ctx context.Context, tx pgx.Tx) (map[string]Report, error) {
	var status, stage string
	var names []string
	var reports []Report
	var complete bool
	err := tx.QueryRow(ctx, `SELECT id::text,stage,status,mode,tables,started_on,coalesce(finished_on,started_on),finished_on IS NOT NULL,report
    FROM easycla.import_runs ORDER BY started_on DESC LIMIT 1`).Scan(&v.RunID, &stage, &status, &v.Mode, &names, &v.Started, &v.Finished, &complete, &reports)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, diagnostic.Message("no import run found")
	}
	if err != nil {
		return nil, err
	}
	if !complete || stage != v.Stage || status != "done" || v.Mode == "dry-run" || !slices.Equal(names, sourceNames()) || len(reports) != len(sources) {
		return nil, diagnostic.Message("require a complete import of the selected stage")
	}
	var consistent bool
	err = tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM easycla.import_runs WHERE stage <> $1 OR status='running')
 AND (SELECT count(*) FROM easycla.import_checkpoints) = $3
 AND NOT EXISTS (SELECT FROM easycla.import_quarantine q LEFT JOIN easycla.import_checkpoints c USING (source_table) WHERE q.run_id IS DISTINCT FROM $2::uuid OR c.source_table IS NULL)
 AND NOT EXISTS (
   SELECT FROM easycla.import_runs r CROSS JOIN LATERAL jsonb_array_elements(r.report) p
   LEFT JOIN easycla.import_checkpoints c ON c.source_table = r.stage||'/'||(p->>'table')
   WHERE r.id=$2::uuid AND (c.run_id IS DISTINCT FROM r.id OR c.finished_on IS NULL OR c.last_key IS NOT NULL
       OR c.report IS DISTINCT FROM p OR c.scanned<>(p->>'scanned')::bigint OR c.quarantined<>(p->>'skipped')::bigint
       OR c.imported<>coalesce((SELECT sum((value->>'inserted')::bigint+(value->>'updated')::bigint)
                                FROM jsonb_each(p->'changes')),0)))`, v.Stage, v.RunID, len(sources)).Scan(&consistent)
	if err != nil {
		return nil, err
	}
	if !consistent {
		return nil, diagnostic.Message("stale or incomplete import checkpoints")
	}
	byName := make(map[string]Report)
	for i, r := range reports {
		if r.Table != names[i] {
			return nil, diagnostic.Message("invalid import report order")
		}
		byName[r.Table] = r
		p := &PassCheck{Warnings: r.Warnings}
		for _, c := range r.Changes {
			p.Changes.Inserted += c.Inserted
			p.Changes.Updated += c.Updated
			p.Changes.Deleted += c.Deleted
		}
		v.Passes[r.Table] = p
	}
	return byName, nil
}

type rejection struct{ reason, detail string }

func (v *Verification) exclusions(ctx context.Context, tx pgx.Tx, report Report) (map[string]rejection, error) {
	out := map[string]rejection{}
	reasons := map[string]int64{}
	var warnings, excluded int64
	rows, err := tx.Query(ctx, `SELECT source_id,reason,coalesce(detail,''),warning
   FROM easycla.import_quarantine WHERE source_table=$1`, v.Stage+"/"+report.Table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var r rejection
		var warning bool
		if err := rows.Scan(&id, &r.reason, &r.detail, &warning); err != nil {
			return nil, err
		}
		reasons[r.reason]++
		if warning {
			warnings++
			continue
		}
		excluded++
		if _, ok := out[id]; ok {
			v.difference(report.Table+": multiple exclusions", 1)
		}
		out[id] = r
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if warnings != report.Warnings || excluded != report.Skipped || !gomaps.Equal(reasons, report.Reasons) {
		v.difference(report.Table+": quarantine totals disagree", 1)
	}
	return out, nil
}

func (v *Verification) balance(r Report, total int64) {
	p := v.Passes[r.Table]
	if total != r.Scanned || p.Scanned+r.OtherPass != r.Scanned || r.Scanned != r.Accepted+r.Skipped+r.OtherPass {
		v.difference(r.Table+": source count changed", 1)
	}
	if p.Matched != r.Accepted || p.Excluded != r.Skipped {
		v.difference(r.Table+": disposition totals disagree", 1)
	}
}

type keyCheck struct{ pass, key, table, column string }

var keyChecks = []keyCheck{
	{"projects", "project_id", "cla_groups", "id"},
	{"projects-cla-groups", "project_sfid", "cla_group_projects", "legacy_project_sfid"},
	{"companies", "company_id", "signing_entities", "id"},
	{"approvals", "approval_id", "approval_list_entries", "id"},
	{"cla-manager-requests", "request_id", "ccla_manager_requests", "id"},
	{"repositories", "repository_id", "repositories", "id"},
	{"github-orgs", "organization_name", "github_organizations", "name"},
	{"gitlab-orgs", "organization_id", "gitlab_groups", "id"},
	{"gerrit-instances", "gerrit_id", "gerrit_instances", "id"},
	{"events", "event_id", "activity_events", "id"},
}

func (v *Verification) keys(ctx context.Context, tx pgx.Tx, source reader, spec keyCheck, report Report, inventory map[string]bool) error {
	rejected, err := v.exclusions(ctx, tx, report)
	if err != nil {
		return err
	}
	type targetKey struct {
		generated, sanctioned                  bool
		externalID                             string
		group                                  string
		icla, ccla, requiresICLA               bool
		foundation, enabled, deleted, enforced bool
		parent                                 string
		conflict                               bool
	}
	targets := map[string]targetKey{}
	var args []any
	sql := "SELECT " + pgx.Identifier{spec.column}.Sanitize() + "::text FROM " + pgx.Identifier{"easycla", spec.table}.Sanitize()
	var groups map[string]bool
	switch spec.pass {
	case "projects":
		args = append(args, v.Stage+"/projects", foundationConflict)
		sql = `SELECT g.id::text, g.icla_enabled, g.ccla_enabled, g.ccla_requires_icla,
 coalesce(g.legacy_foundation_sfid,''), g.foundation_project_uid IS NOT NULL,
 EXISTS(SELECT 1 FROM easycla.import_quarantine q WHERE q.source_table=$1 AND q.source_id=g.id::text
    AND q.warning AND q.reason='foundation unmapped' AND q.detail=g.legacy_foundation_sfid),
 EXISTS(SELECT 1 FROM easycla.import_quarantine q WHERE q.source_table=$1 AND q.source_id=g.id::text
    AND q.warning AND q.reason=$2)
 FROM easycla.cla_groups g`
	case "projects-cla-groups":
		sql = "SELECT legacy_project_sfid,cla_group_id::text,is_foundation FROM easycla.cla_group_projects"
	case "repositories":
		groups = map[string]bool{}
		groupRows, err := tx.Query(ctx, "SELECT id::text FROM easycla.cla_groups")
		if err != nil {
			return err
		}
		var id string
		if _, err := pgx.ForEachRow(groupRows, []any{&id}, func() error { groups[id] = true; return nil }); err != nil {
			return err
		}
		sql = `SELECT id::text,coalesce(cla_group_id::text,''),enabled,is_remote_deleted,was_cla_enforced
               FROM easycla.repositories`
	case "approvals":
		sql = "SELECT id::text,ccla_id::text,criteria,value,active FROM easycla.approval_list_entries"
	case "companies":
		args = append(args, v.Stage+"/companies")
		sql = `SELECT e.id::text,coalesce(e.legacy_external_id,''),coalesce(e.b2b_org_uid,''),q.source_id IS NOT NULL,e.is_sanctioned
       FROM easycla.signing_entities e LEFT JOIN easycla.import_quarantine q
       ON q.source_id=e.id::text AND q.source_table=$1 AND q.warning AND q.reason='company has no verified b2b_org'`
	}
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var target targetKey
		switch spec.pass {
		case "projects":
			var resolved, unmapped bool
			if err := rows.Scan(&key, &target.icla, &target.ccla, &target.requiresICLA,
				&target.parent, &resolved, &unmapped, &target.conflict); err != nil {
				return err
			}
			if resolved != (target.parent != "" && !unmapped) {
				v.difference("projects: foundation mapping", 1)
			}
		case "projects-cla-groups":
			if err := rows.Scan(&key, &target.group, &target.foundation); err != nil {
				return err
			}
		case "repositories":
			if err := rows.Scan(&key, &target.group, &target.enabled, &target.deleted, &target.enforced); err != nil {
				return err
			}
		case "approvals":
			var id, criteria, value string
			var active bool
			if err := rows.Scan(&key, &id, &criteria, &value, &active); err != nil {
				return err
			}
			// CCLA lists may produce active approvals with no approvals-table row.
			target.generated = active && key == derivedID("approval_list_entries", id, criteria, strings.ToLower(value)).String()
		case "companies":
			var sfid, org string
			var missing bool
			if err := rows.Scan(&key, &sfid, &org, &missing, &target.sanctioned); err != nil {
				return err
			}
			target.externalID = sfid
			if org == "" {
				v.UnlinkedCompanies++
			}
			if missing != (org == "") || org != "" && (!salesforceAccountID.MatchString(sfid) || len(org) != 18 || !strings.HasPrefix(org, sfid)) {
				v.difference("companies: inconsistent member link", 1)
			}
		default:
			if err := rows.Scan(&key); err != nil {
				return err
			}
		}
		if _, ok := targets[key]; ok {
			v.difference(spec.pass+": duplicate target key", 1)
		}
		targets[key] = target
	}
	if err := rows.Err(); err != nil {
		return err
	}
	fields := []string{spec.key}
	var docs map[string]storedDocument
	var links map[string]string
	switch spec.pass {
	case "projects":
		links, err = linkedFoundations(ctx, source)
		if err != nil {
			return err
		}
		fields = append(fields, "foundation_sfid", "project_external_id", "project_individual_documents", "project_corporate_documents",
			"project_icla_enabled", "project_ccla_enabled", "project_ccla_requires_icla_signature")
		docs, err = v.loadDocuments(ctx, tx)
		if err != nil {
			return err
		}
	case "projects-cla-groups":
		fields = append(fields, "cla_group_id", "foundation_sfid")
	case "repositories":
		fields = append(fields, "repository_project_id", "enabled", "is_remote_deleted", "was_cla_enforced")
	case "companies":
		fields = append(fields, "company_external_id", "is_sanctioned")
	}
	p := v.Passes[spec.pass]
	err = source.Scan(ctx, spec.pass, nil, fields, func(page dynamo.Page) error {
		for _, it := range page.Items {
			p.Scanned++
			raw := str(it, spec.key)
			id := raw
			if spec.column == "id" {
				id = cmp.Or(uuidStr(it, spec.key), raw)
			}
			if id == "" && spec.pass == "projects-cla-groups" {
				id = str(it, "cla_group_id")
			}
			target, found := targets[id]
			_, excluded := rejected[id]
			if !excluded && id != raw {
				_, excluded = rejected[raw]
			}
			switch {
			case found == excluded:
				v.difference(spec.pass+": expected exactly one target or exclusion", 1)
			case found:
				p.Matched++
				switch spec.pass {
				case "projects":
					v.projectDocuments(it, id, docs, inventory)
					parent, conflict := groupFoundation(it, links)
					if target.parent != parent || target.conflict != conflict {
						v.difference("projects: foundation", 1)
					}
					if target.icla != boolean(it, "project_icla_enabled", true) ||
						target.ccla != boolean(it, "project_ccla_enabled", true) ||
						target.requiresICLA != boolean(it, "project_ccla_requires_icla_signature", false) {
						v.difference("projects: CLA switches", 1)
					}
				case "projects-cla-groups":
					if target.group != uuidStr(it, "cla_group_id") {
						v.difference("projects-cla-groups: CLA Group", 1)
					}
					if target.foundation != (str(it, "foundation_sfid") == id) {
						v.difference("projects-cla-groups: foundation", 1)
					}
				case "repositories":
					group := uuidStr(it, "repository_project_id")
					if !groups[group] {
						group = ""
					}
					if target.group != group {
						v.difference("repositories: CLA Group", 1)
					}
					if target.enabled != boolean(it, "enabled", true) ||
						target.deleted != boolean(it, "is_remote_deleted", false) ||
						target.enforced != boolean(it, "was_cla_enforced", false) {
						v.difference("repositories: enforcement", 1)
					}
				case "companies":
					if target.sanctioned != boolean(it, "is_sanctioned", false) {
						v.difference("companies: sanctions flag", 1)
					}
					if target.externalID != str(it, "company_external_id") {
						v.difference("companies: changed external id", 1)
					}
				}
			default:
				p.Excluded++
			}
			delete(targets, id)
			delete(rejected, id)
			delete(rejected, raw)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, target := range targets {
		if !target.generated {
			v.difference(spec.pass+": target missing from source", 1)
		}
	}
	v.difference(spec.pass+": exclusion missing from source", int64(len(rejected)))
	v.difference("projects: extra document", int64(len(docs)))
	v.balance(report, p.Scanned)
	return nil
}

type storedDocument struct {
	group, kind string
	key         *string
	warned      bool
}

func (v *Verification) loadDocuments(ctx context.Context, tx pgx.Tx) (map[string]storedDocument, error) {
	rows, err := tx.Query(ctx, `SELECT d.id::text,d.cla_group_id::text,d.cla_type,d.storage_key,EXISTS(
 SELECT FROM easycla.import_quarantine q WHERE q.source_id=d.id::text AND q.source_table=$1
 AND q.warning AND q.reason IN ('document has no usable storage reference','document URL outside the stage bucket or invalid'))
 FROM easycla.cla_group_documents d`, v.Stage+"/projects")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	docs := map[string]storedDocument{}
	for rows.Next() {
		var id string
		var doc storedDocument
		if err := rows.Scan(&id, &doc.group, &doc.kind, &doc.key, &doc.warned); err != nil {
			return nil, err
		}
		docs[id] = doc
	}
	return docs, rows.Err()
}

func (v *Verification) projectDocuments(it dynamo.Item, group string, targets map[string]storedDocument, inventory map[string]bool) {
	for kind, attr := range map[string]string{"icla": "project_individual_documents", "ccla": "project_corporate_documents"} {
		for i, doc := range maps(it, attr) {
			major, ok := num(doc, "document_major_version")
			if !ok {
				continue
			}
			minor, _ := num(doc, "document_minor_version")
			created, dated := timeAttr(doc, "document_creation_date")
			id := groupDocumentID(group, kind, major, minor, i, created, dated)
			got, ok := targets[id]
			if !ok || got.group != group || got.kind != kind {
				v.difference("projects: missing or misassigned document", 1)
				continue
			}
			delete(targets, id)
			want := documentStorageKey(v.Stage, doc)
			if want == "" {
				v.UnlinkedDocuments++
				if got.key != nil || !got.warned {
					v.difference("projects: invalid document reference", 1)
				}
			} else {
				v.GroupDocumentKeys++
				if got.key == nil || *got.key != want || got.warned {
					v.difference("projects: document storage key", 1)
				}
				if inventory != nil && !inventory[want] {
					v.difference("group PDF missing from inventory", 1)
				}
			}
		}
	}
}
