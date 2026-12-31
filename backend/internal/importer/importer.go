// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

// Package importer copies today's EasyCLA tables (DynamoDB, read only) into the easycla schema.
//
// A run scans each selected source table page by page and upserts the rows by their ids, so a
// run can be repeated at any time and continues an interrupted scan from its checkpoint. A row the
// schema cannot take goes to import_quarantine with its id and the reason, never a copy of the row.
package importer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	gomaps "maps"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
)

// Options of one run.
type Options struct {
	UserCheckTTL time.Duration
	PrepareUsers bool // preflight signer checks without writing any service data
	Directory    directory
	Stage        string
	Tables       []string // source table names in import order; empty = all known tables
	Clean        bool     // empty the easycla tables and import everything again
	DryRun       bool     // read and convert, write nothing
	Limit        int      // stop each table after this many scanned rows (0 = all); for smoke tests
}

// Source describes one pass over a DynamoDB table.
type Source struct {
	Name    string                                                    // pass name and checkpoint key, e.g. "signatures:ccla"
	Table   string                                                    // short table name; empty = Name
	Targets []string                                                  // Postgres tables written, in FK order
	Convert func(ctx context.Context, b *batch, it dynamo.Item) error // converts one item into writes
}

func (s Source) table() string {
	if s.Table != "" {
		return s.Table
	}
	return s.Name
}

type reader interface {
	Describe(context.Context, string) (int64, error)
	Scan(context.Context, string, dynamo.Key, []string, func(dynamo.Page) error) error
}

// Importer holds the connections of a run.
type Importer struct {
	reader    reader
	pool      *pgxpool.Pool
	log       *slog.Logger
	runID     string
	conn      *pgx.Conn
	lastCheck time.Time
	plan      *selection
	opts      Options
}

// New wires a reader and a pool.
func New(reader reader, pool *pgxpool.Pool, log *slog.Logger, opts Options) *Importer {
	return &Importer{reader: reader, pool: pool, log: log, opts: opts}
}

// Changes counts actual service rows, excluding import bookkeeping.
type Changes struct {
	Inserted int64 `json:"inserted"`
	Updated  int64 `json:"updated"`
	Deleted  int64 `json:"deleted"`
}

// UserChecks counts signer decisions by source record, including cached results.
type UserChecks struct {
	Matched    int64 `json:"matched"`
	GitHubOnly int64 `json:"github_only"`
	Missing    int64 `json:"missing"`
	Mismatch   int64 `json:"mismatch"`
	Reused     int64 `json:"reused"`
}

type Report struct {
	UserChecks *UserChecks        `json:"user_checks,omitempty"`
	Table      string             `json:"table"`
	Scanned    int64              `json:"scanned"`
	Accepted   int64              `json:"accepted"`
	OtherPass  int64              `json:"other_pass,omitempty"`
	Skipped    int64              `json:"skipped"`
	Warnings   int64              `json:"warnings"`
	Resumed    bool               `json:"resumed"`
	Changes    map[string]Changes `json:"changes"`
	Reasons    map[string]int64   `json:"reasons"`
}

func (im *Importer) Run(ctx context.Context) (reports []Report, err error) {
	srcs, err := selectSources(im.opts.Tables)
	if err != nil {
		return nil, err
	}
	if im.opts.Stage != "dev" && im.opts.Stage != "prod" {
		return nil, errors.New("invalid import stage")
	}
	if im.opts.UserCheckTTL != 0 && (im.opts.UserCheckTTL < time.Second || im.opts.UserCheckTTL > 24*time.Hour || im.opts.DryRun) {
		return nil, errors.New("--user-check-ttl requires a live run and a duration between 1s and 24h")
	}
	if im.opts.PrepareUsers {
		if im.opts.UserCheckTTL == 0 || im.opts.Clean || len(im.opts.Tables) != 0 || im.opts.Limit != 0 {
			return nil, errors.New("--prepare-users requires --user-check-ttl and cannot be combined with --clean, --tables or --limit")
		}
		srcs, err = selectSources([]string{"users"})
		if err != nil {
			return nil, err
		}
	}
	if im.opts.Limit < 0 {
		return nil, errors.New("negative limit")
	}
	if im.opts.Clean && (im.opts.DryRun || len(im.opts.Tables) != 0 || im.opts.Limit != 0) {
		return nil, errors.New("--clean requires an unrestricted full import")
	}
	if !im.opts.DryRun {
		if im.opts.Directory == nil {
			return nil, errors.New("live import requires platform lookups")
		}
		conn, err := im.pool.Acquire(ctx)
		if err != nil {
			return nil, err
		}
		// All writes run on the lock's session. Losing the connection also stops the writer.
		im.conn = conn.Hijack()
		defer func() { _ = im.conn.Close(context.Background()) }()
		var locked bool
		if err := im.conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext(current_database()),hashtext('easycla.import'))`).Scan(&locked); err != nil {
			return nil, err
		}
		if !locked {
			return nil, errors.New("another EasyCLA import is running")
		}
		var ready bool
		if err := im.conn.QueryRow(ctx, `SELECT current_schema()='easycla' AND version>=5 AND NOT dirty
              AND current_setting('track_counts')='on' FROM public.easycla_schema_migrations`).Scan(&ready); err != nil {
			return nil, fmt.Errorf("check schema: %w", err)
		}
		if !ready {
			return nil, errors.New("apply EasyCLA migrations and enable PostgreSQL track_counts before importing")
		}
		if err := checkCutover(ctx, im.conn); err != nil {
			return nil, err
		}
		var other bool
		if err := im.conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM import_runs WHERE stage <> $1)`, im.opts.Stage).Scan(&other); err != nil {
			return nil, err
		}
		if other {
			return nil, errors.New("database already used for a different source stage")
		}
	}
	seen := map[string]bool{}
	for _, src := range srcs {
		if seen[src.table()] {
			continue
		}
		count, err := im.reader.Describe(ctx, src.table())
		if err != nil {
			return nil, err
		}
		im.log.Info("preflight", "table", src.table(), "approx_rows", count)
		seen[src.table()] = true
	}
	im.plan = newSelection(im.opts.Directory)
	if !im.opts.DryRun {
		if err := im.startRun(ctx, srcs); err != nil {
			return nil, err
		}
		im.log.Info("run started", "run_id", im.runID, "stage", im.opts.Stage)
		defer func() { err = im.finishRun(reports, err) }()
	}
	// A fresh pass must invalidate even an unexpired decision from an older
	// run. A subsequent cached import must never restore a rejected username.
	if !im.opts.DryRun && (seen["users"] || slices.Contains(im.opts.Tables, "signatures:user")) {
		if _, err := im.conn.Exec(ctx, `DELETE FROM import_user_checks WHERE checked_on < NOW() - $1 * INTERVAL '1 second'`, im.opts.UserCheckTTL.Seconds()); err != nil {
			return nil, err
		}
	}
	if err := im.prepare(ctx, srcs); err != nil {
		return nil, err
	}
	if im.opts.PrepareUsers {
		c := &im.plan.checks
		n := c.Matched + c.Missing + c.Mismatch
		return []Report{{Table: "users:checks", Scanned: n, Accepted: n, UserChecks: c}}, nil
	}
	if im.opts.Clean {
		if err := im.clean(ctx); err != nil {
			return nil, err
		}
	}
	for _, src := range srcs {
		r, err := im.importSource(ctx, src)
		reports = append(reports, r)
		if err != nil {
			return reports, err
		}
	}
	return reports, nil
}

func selectSources(names []string) ([]Source, error) {
	if len(names) == 0 {
		return sources, nil
	}
	known := sourceNames()
	for i, n := range names {
		if !slices.Contains(known, n) || slices.Contains(names[:i], n) {
			return nil, fmt.Errorf("unknown or repeated source %q; known: %s", n, strings.Join(known, ", "))
		}
	}
	var out []Source
	for _, s := range sources {
		if slices.Contains(names, s.Name) {
			out = append(out, s)
		}
	}
	return out, nil
}

func sourceNames() []string {
	var out []string
	for _, s := range sources {
		out = append(out, s.Name)
	}
	return out
}

func (im *Importer) startRun(ctx context.Context, srcs []Source) error {
	mode := "incremental"
	if im.opts.Clean {
		mode = "clean"
	}
	var names []string
	for _, s := range srcs {
		names = append(names, s.Name)
	}
	if im.opts.PrepareUsers {
		names = []string{"users:checks"}
	}
	if _, err := im.conn.Exec(ctx, `UPDATE import_runs SET status='failed',finished_on=NOW(),note='interrupted before completion'
          WHERE status='running'`); err != nil {
		return err
	}
	return im.conn.QueryRow(ctx,
		`INSERT INTO import_runs (stage, mode, tables) VALUES ($1, $2, $3) RETURNING id::text`,
		im.opts.Stage, mode, names).Scan(&im.runID)
}

// finishRun records the outcome with a context of its own, so an interrupted run is closed too.
func (im *Importer) finishRun(reports []Report, runErr error) error {
	status, note := "done", ""
	if runErr != nil {
		status, note = "failed", runErr.Error()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := im.conn.Exec(ctx,
		`UPDATE import_runs SET status = $2, finished_on = NOW(), note = NULLIF($3, ''), report=$4 WHERE id = $1::uuid`,
		im.runID, status, note, reports); err != nil && runErr == nil {
		return err
	}
	return runErr
}

// cleanOrder lists every table of the service schema; TRUNCATE empties them together.
var cleanOrder = []string{
	"activity_events", "signing_requests", "signatures", "approval_list_entries", "ccla_manager_requests",
	"ccla_managers", "cclas", "signing_entities", "user_emails", "user_identities", "users",
	"repositories", "gerrit_instances", "gitlab_groups", "github_organizations", "cla_group_maintainers",
	"cla_group_projects", "cla_group_documents", "cla_groups",
}

func checkCutover(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) error {
	var enabled bool
	if err := q.QueryRow(ctx, `SELECT cutover_on IS NULL FROM easycla.import_control WHERE singleton FOR SHARE`).Scan(&enabled); err != nil {
		return fmt.Errorf("check cutover: %w", err)
	}
	if !enabled {
		return errors.New("EasyCLA has cut over, import is disabled")
	}
	return nil
}

func (im *Importer) clean(ctx context.Context) error {
	im.log.Info("clean mode: emptying the easycla tables")
	tx, err := im.conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := checkCutover(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "TRUNCATE "+strings.Join(cleanOrder, ", ")); err != nil {
		return fmt.Errorf("truncate: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM import_quarantine`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM import_checkpoints`); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (im *Importer) importSource(ctx context.Context, src Source) (Report, error) {
	rep := Report{Table: src.Name, Changes: map[string]Changes{}, Reasons: map[string]int64{}}
	for _, t := range src.Targets {
		rep.Changes[t] = Changes{}
	}
	if !im.opts.DryRun && im.plan.groups == nil && (src.Name == "repositories" || src.Name == "github-orgs" || src.Name == "gitlab-orgs") {
		rows, err := im.conn.Query(ctx, `SELECT id::text FROM cla_groups`)
		if err != nil {
			return rep, err
		}
		groups, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return rep, err
		}
		im.plan.groups = make(map[string]bool, len(groups))
		for _, id := range groups {
			im.plan.groups[id] = true
		}
	}
	log := im.log.With("table", src.Name)
	start, err := im.loadCheckpoint(ctx, im.key(src), &rep)
	if err != nil {
		return rep, err
	}
	if src.Name == "users" && !im.opts.DryRun {
		rep.UserChecks = &im.plan.checks
	}
	log.Info("scan start", "resumed", rep.Resumed, "dry_run", im.opts.DryRun)
	stop := errors.New("limit reached")
	err = im.reader.Scan(ctx, src.table(), start, src.fields(), func(page dynamo.Page) error {
		next := rep
		next.Changes = gomaps.Clone(rep.Changes)
		next.Reasons = gomaps.Clone(rep.Reasons)
		b := &batch{source: im.key(src), plan: im.plan}
		for _, it := range page.Items {
			next.Scanned++
			first := len(b.writes)
			if src.Table == "signatures" && (src.Name == "signatures:ccla") != (str(it, "signature_type") == "ccla") {
				next.OtherPass++
			} else if err := src.Convert(ctx, b, it); err != nil {
				return fmt.Errorf("convert %s: %w", src.Name, err)
			}
			if len(b.writes) > first {
				b.writes[first].end = len(b.writes)
			}
			if im.opts.Limit > 0 && next.Scanned >= int64(im.opts.Limit) {
				break
			}
		}
		if im.opts.DryRun {
			next.record(b)
		} else if err := im.writeBatch(ctx, b, page.LastKey, &next); err != nil {
			return err
		}
		rep = next
		log.Info("page done", "scanned", rep.Scanned, "skipped", rep.Skipped, "warnings", rep.Warnings)
		if im.opts.Limit > 0 && rep.Scanned >= int64(im.opts.Limit) {
			return stop
		}
		return nil
	})
	if errors.Is(err, stop) {
		err = nil
	}
	return rep, err
}

// Keep the legacy OAuth token out of the scan result.
func (s Source) fields() []string {
	if s.Table == "signatures" {
		return strings.Fields(`signature_id signature_type signature_project_id signature_reference_id signature_user_ccla_company_id
            signature_signed signature_approved signed_on user_docusign_date_signed date_created approx_date_created date_modified
            user_docusign_raw_xml signature_envelope_id signature_document_major_version signature_document_minor_version
            signature_embargo_acked date_invalidated invalidated_by invalidation_reason invalidation_note note Note
            signing_entity_name signature_reference_name signatory_name user_docusign_name auto_create_ecla signature_acl
            email_whitelist domain_whitelist github_whitelist github_org_whitelist gitlab_username_approval_list gitlab_org_approval_list
            signature_return_url_type user_github_id user_github_username user_lf_username user_name user_email user_gitlab_username`)
	}
	if s.Name == "gitlab-orgs" {
		return strings.Fields("organization_id organization_name external_gitlab_group_id organization_full_path organization_url project_sfid organization_sfid enabled auto_enabled auto_enabled_cla_group_id branch_protection_enabled note date_created date_modified")
	}
	return nil
}

func (r *Report) record(b *batch) {
	for _, q := range b.quarantine {
		if q.warning {
			r.Warnings++
		} else {
			r.Skipped++
		}
		r.Reasons[q.reason]++
	}
	r.Accepted = r.Scanned - r.OtherPass - r.Skipped
}

// batch collects the writes of one page: statements with arguments, and quarantine rows.
type batch struct {
	source     string
	writes     []write
	quarantine []quarantineRow
	plan       *selection
}

type write struct {
	sql  string
	args []any
	id   string
	// when set, this query runs first and must return '' for the statement to run; any other
	// text is the quarantine reason for source id `id`
	probe     string
	probeArgs []any
	end       int // skip dependent writes too if the parent is rejected
}

type quarantineRow struct {
	id, reason, detail string
	warning            bool
}

func (b *batch) exec(sql string, args ...any) {
	b.writes = append(b.writes, write{sql: sql, args: args})
}

// guarded runs probe first (a SELECT of one text); a non-empty answer is the reason the row is
// quarantined instead of written. Used where several parents can be missing.
func (b *batch) guarded(id, probe string, probeArgs []any, sql string, args ...any) {
	b.writes = append(b.writes, write{sql: sql, args: args, id: id, probe: probe, probeArgs: probeArgs})
}

func (b *batch) skip(id, reason, detail string) {
	b.quarantine = append(b.quarantine, quarantineRow{id: id, reason: reason, detail: detail})
}

func (b *batch) warn(id, reason, detail string) {
	b.quarantine = append(b.quarantine, quarantineRow{id: id, reason: reason, detail: detail, warning: true})
}

// writeBatch applies one page in one transaction: the rows, the quarantine and the checkpoint.
// The session setting keeps the source's updated_on instead of the import time.
func (im *Importer) writeBatch(ctx context.Context, b *batch, lastKey dynamo.Key, rep *Report) error {
	tx, err := im.conn.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := checkCutover(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SET LOCAL easycla.keep_updated_on = 'on'`); err != nil {
		return err
	}

	before, err := tableChanges(ctx, tx)
	if err != nil {
		return err
	}
	var pending pgx.Batch
	flush := func() error {
		if pending.Len() == 0 {
			return nil
		}
		err := tx.SendBatch(ctx, &pending).Close()
		pending = pgx.Batch{}
		return err
	}
	for i := 0; i < len(b.writes); i++ {
		w := b.writes[i]
		if w.probe != "" {
			if err := flush(); err != nil {
				return fmt.Errorf("write %s: %w", b.source, err)
			}
			var reason string
			if err := tx.QueryRow(ctx, w.probe, w.probeArgs...).Scan(&reason); err != nil {
				return fmt.Errorf("probe %s: %w", firstWords(w.sql), err)
			}
			if reason != "" {
				b.skip(w.id, reason, "")
				i = max(i, w.end-1)
				continue
			}
		}
		pending.Queue(w.sql, w.args...)
	}
	for _, q := range b.quarantine {
		pending.Queue(`INSERT INTO import_quarantine(source_table,source_id,reason,detail,run_id,warning)
           VALUES($1,$2,$3,NULLIF($4,''),$5::uuid,$6)
           ON CONFLICT(source_table,source_id,reason) DO UPDATE SET detail=EXCLUDED.detail,warning=EXCLUDED.warning,run_id=EXCLUDED.run_id,created_on=NOW()`, b.source, q.id, q.reason, q.detail, im.runID, q.warning)
	}
	if err := flush(); err != nil {
		return fmt.Errorf("write %s: %w", b.source, err)
	}
	rep.record(b)
	after, err := tableChanges(ctx, tx)
	if err != nil {
		return err
	}
	for name, c := range after {
		initial := before[name]
		diff := Changes{c.Inserted - initial.Inserted, c.Updated - initial.Updated, c.Deleted - initial.Deleted}
		if diff == (Changes{}) {
			continue
		}
		old := rep.Changes[name]
		rep.Changes[name] = Changes{old.Inserted + diff.Inserted, old.Updated + diff.Updated, old.Deleted + diff.Deleted}
	}
	if im.opts.Limit > 0 {
		return tx.Commit(ctx)
	}
	var keyJSON any
	if lastKey != nil {
		raw, err := attributevalue.MarshalMapJSON(lastKey)
		if err != nil {
			return fmt.Errorf("checkpoint key: %w", err)
		}
		keyJSON = raw
	} else {
		// Remove previous reasons before reclassifying. The new reason can
		// collide with the same finding from the last successful run.
		if _, err := tx.Exec(ctx, `DELETE FROM import_quarantine WHERE source_table=$1 AND run_id IS DISTINCT FROM $2::uuid`, b.source, im.runID); err != nil {
			return err
		}
		if err := im.checkDuplicateTargets(ctx, tx, b.source, rep); err != nil {
			return err
		}
	}
	var imported int64
	for _, v := range rep.Changes {
		imported += v.Inserted + v.Updated
	}
	if _, err := tx.Exec(ctx, `INSERT INTO import_checkpoints (source_table,run_id,last_key,scanned,imported,quarantined,finished_on,updated_on,report)
   VALUES ($1,$2::uuid,$3::jsonb,$4,$5,$6,CASE WHEN $3::jsonb IS NULL THEN NOW() END,NOW(),$7)
   ON CONFLICT(source_table) DO UPDATE SET run_id=EXCLUDED.run_id,last_key=EXCLUDED.last_key,scanned=EXCLUDED.scanned,
     imported=EXCLUDED.imported,quarantined=EXCLUDED.quarantined,finished_on=EXCLUDED.finished_on,updated_on=NOW(),report=EXCLUDED.report`,
		b.source, im.runID, keyJSON, rep.Scanned, imported, rep.Skipped, rep); err != nil {
		return fmt.Errorf("checkpoint: %w", err)
	}
	return tx.Commit(ctx)
}

// A winner can be rejected on a later page. Report its missing parent for
// the whole set rather than directing operators to a nonexistent target.
func (im *Importer) checkDuplicateTargets(ctx context.Context, tx pgx.Tx, source string, rep *Report) error {
	reason := map[string]string{"signatures:ccla": "signed twice", "signatures:user": "repeated acknowledgement", "approvals": "repeated active entry"}[rep.Table]
	if reason == "" || rep.Reasons[reason] == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `UPDATE import_quarantine AS duplicate
       SET reason=winner.reason, detail=NULL
       FROM import_quarantine AS winner
       WHERE duplicate.source_table=$1 AND duplicate.run_id=$2 AND duplicate.reason=$3
         AND winner.source_table=duplicate.source_table AND winner.run_id=duplicate.run_id
         AND winner.source_id=duplicate.detail AND NOT winner.warning AND winner.reason<>$3
       RETURNING winner.reason`, source, im.runID, reason)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var parent string
		if err := rows.Scan(&parent); err != nil {
			return err
		}
		rep.Reasons[reason]--
		rep.Reasons[parent]++
	}
	if rep.Reasons[reason] == 0 {
		delete(rep.Reasons, reason)
	}
	return rows.Err()
}

// A backend can retain unflushed counts from earlier pages. Measure the
// difference inside one transaction, including children and data-changing CTEs.
func tableChanges(ctx context.Context, tx pgx.Tx) (map[string]Changes, error) {
	rows, err := tx.Query(ctx, `SELECT relname,n_tup_ins,n_tup_upd,n_tup_del FROM pg_stat_xact_user_tables
        WHERE schemaname='easycla' AND relname NOT LIKE 'import_%' AND n_tup_ins+n_tup_upd+n_tup_del>0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Changes{}
	for rows.Next() {
		var name string
		var c Changes
		if err := rows.Scan(&name, &c.Inserted, &c.Updated, &c.Deleted); err != nil {
			return nil, err
		}
		out[name] = c
	}
	return out, rows.Err()
}

func (im *Importer) loadCheckpoint(ctx context.Context, source string, rep *Report) (dynamo.Key, error) {
	if im.opts.DryRun {
		return nil, nil
	}
	var raw, report []byte
	var previous string
	err := im.conn.QueryRow(ctx, `SELECT last_key,report,run_id::text FROM import_checkpoints WHERE source_table=$1 AND finished_on IS NULL AND last_key IS NOT NULL AND report IS NOT NULL`, source).Scan(&raw, &report, &previous)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if im.opts.Limit > 0 {
		return nil, fmt.Errorf("resume interrupted %s without --limit first", source)
	}
	if err := json.Unmarshal(report, rep); err != nil {
		return nil, err
	}
	key, err := attributevalue.UnmarshalMapJSON(raw)
	if err != nil {
		return nil, fmt.Errorf("stored checkpoint of %s: %w", source, err)
	}
	rep.Resumed = true
	// Carry the earlier pages' findings with their checkpoint, even if killed before the next page.
	tx, err := im.conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, table := range []string{"import_quarantine", "import_checkpoints"} {
		if _, err := tx.Exec(ctx, "UPDATE "+table+" SET run_id=$1 WHERE source_table=$2 AND run_id=$3", im.runID, source, previous); err != nil {
			return nil, err
		}
	}
	return key, tx.Commit(ctx)
}

func firstWords(s string) string {
	f := strings.Fields(s)
	if len(f) > 3 {
		f = f[:3]
	}
	return strings.Join(f, " ")
}

// key names a pass in the bookkeeping tables; the stage is part of it, so a checkpoint of one stage
// is never resumed by a run on another.
func (im *Importer) key(src Source) string { return im.opts.Stage + "/" + src.Name }
