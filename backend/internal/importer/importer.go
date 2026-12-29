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
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
)

// Options of one run.
type Options struct {
	Stage  string
	Tables []string // source table names in import order; empty = all known tables
	Clean  bool     // empty the easycla tables and import everything again
	DryRun bool     // read and convert, write nothing
	Limit  int      // stop each table after this many scanned rows (0 = all); for smoke tests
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

// Importer holds the connections of a run.
type Importer struct {
	reader *dynamo.Reader
	pool   *pgxpool.Pool
	log    *slog.Logger
	runID  string
	opts   Options
}

// New wires a reader and a pool.
func New(reader *dynamo.Reader, pool *pgxpool.Pool, log *slog.Logger, opts Options) *Importer {
	return &Importer{reader: reader, pool: pool, log: log, opts: opts}
}

// Report is the outcome per source table.
type Report struct {
	Table       string
	Scanned     int64
	Imported    int64
	Quarantined int64
	Resumed     bool
}

// Run imports the selected sources in order and returns one report per source.
func (im *Importer) Run(ctx context.Context) ([]Report, error) {
	sources, err := selectSources(im.opts.Tables)
	if err != nil {
		return nil, err
	}
	if !im.opts.DryRun {
		if err := im.startRun(ctx, sources); err != nil {
			return nil, err
		}
		if im.opts.Clean {
			if err := im.clean(ctx); err != nil {
				return nil, im.finishRun(ctx, err)
			}
		}
	}
	var reports []Report
	for _, src := range sources {
		rep, err := im.importSource(ctx, src)
		reports = append(reports, rep)
		if err != nil {
			if !im.opts.DryRun {
				return reports, im.finishRun(ctx, err)
			}
			return reports, err
		}
	}
	if !im.opts.DryRun {
		return reports, im.finishRun(ctx, nil)
	}
	return reports, nil
}

func selectSources(names []string) ([]Source, error) {
	if len(names) == 0 {
		return sources, nil
	}
	var out []Source
	for _, n := range names {
		found := false
		for _, s := range sources {
			if s.Name == n {
				out = append(out, s)
				found = true
			}
		}
		if !found {
			return nil, fmt.Errorf("unknown source table %q; known: %s", n, strings.Join(sourceNames(), ", "))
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
	return im.pool.QueryRow(ctx,
		`INSERT INTO import_runs (stage, mode, tables) VALUES ($1, $2, $3) RETURNING id::text`,
		im.opts.Stage, mode, names).Scan(&im.runID)
}

// finishRun records the outcome with a context of its own, so an interrupted run is closed too.
func (im *Importer) finishRun(_ context.Context, runErr error) error {
	status, note := "done", ""
	if runErr != nil {
		status, note = "failed", runErr.Error()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := im.pool.Exec(ctx,
		`UPDATE import_runs SET status = $2, finished_on = NOW(), note = NULLIF($3, '') WHERE id = $1::uuid`,
		im.runID, status, note); err != nil && runErr == nil {
		return err
	}
	return runErr
}

// cleanOrder lists every table of the service schema; TRUNCATE ... CASCADE empties them together.
var cleanOrder = []string{
	"activity_events", "signing_requests", "signatures", "approval_list_entries", "ccla_manager_requests",
	"ccla_managers", "cclas", "signing_entities", "user_emails", "user_identities", "users",
	"repositories", "gerrit_instances", "gitlab_groups", "github_organizations", "cla_group_maintainers",
	"cla_group_projects", "cla_group_documents", "cla_groups",
}

func (im *Importer) clean(ctx context.Context) error {
	im.log.Info("clean mode: emptying the easycla tables")
	tx, err := im.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "TRUNCATE "+strings.Join(cleanOrder, ", ")+" CASCADE"); err != nil {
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
	rep := Report{Table: src.Name}
	log := im.log.With("table", src.Name)
	count, err := im.reader.Describe(ctx, src.table())
	if err != nil {
		return rep, err
	}
	start, err := im.loadCheckpoint(ctx, im.key(src), &rep)
	if err != nil {
		return rep, err
	}
	log.Info("scan start", "approx_rows", count, "resumed", rep.Resumed, "dry_run", im.opts.DryRun)
	errLimit := errors.New("limit reached")
	err = im.reader.Scan(ctx, src.table(), start, func(page dynamo.Page) error {
		b := newBatch(im.key(src))
		for _, it := range page.Items {
			rep.Scanned++
			if err := src.Convert(ctx, b, it); err != nil {
				return fmt.Errorf("convert %s row: %w", src.Name, err)
			}
			if im.opts.Limit > 0 && rep.Scanned >= int64(im.opts.Limit) {
				break
			}
		}
		limitHit := im.opts.Limit > 0 && rep.Scanned >= int64(im.opts.Limit)
		if !im.opts.DryRun {
			key := page.LastKey
			if limitHit { // a smoke test leaves no half-done checkpoint behind
				key = nil
			}
			if err := im.writeBatch(ctx, b, key, &rep); err != nil {
				return err
			}
		}
		if im.opts.DryRun {
			b.written = len(b.writes)
		}
		rep.Imported += int64(b.written)
		rep.Quarantined += int64(len(b.quarantine))
		log.Info("page done", "scanned", rep.Scanned, "imported", rep.Imported, "quarantined", rep.Quarantined)
		if limitHit {
			return errLimit
		}
		return nil
	})
	if errors.Is(err, errLimit) {
		return rep, nil
	}
	return rep, err
}

// batch collects the writes of one page: statements with arguments, and quarantine rows.
type batch struct {
	source     string
	writes     []write
	quarantine []quarantineRow
	written    int // rows written by writeBatch (a dry run counts the statements)
}

type write struct {
	sql  string
	args []any
	// when set, a statement that writes no row quarantines source id `id` with this reason
	id, ifNoRow string
	// when set, this query runs first and must return '' for the statement to run; any other
	// text is the quarantine reason for source id `id`
	probe     string
	probeArgs []any
}

type quarantineRow struct {
	id, reason, detail string
}

func newBatch(source string) *batch { return &batch{source: source} }

func (b *batch) exec(sql string, args ...any) {
	b.writes = append(b.writes, write{sql: sql, args: args})
}

// execOrSkip writes like exec, but a statement that touches no row (a missing parent) quarantines the source id.
func (b *batch) execOrSkip(id, reason, sql string, args ...any) {
	b.writes = append(b.writes, write{sql: sql, args: args, id: id, ifNoRow: reason})
}

// guarded runs probe first (a SELECT of one text); a non-empty answer is the reason the row is
// quarantined instead of written. Used where several parents can be missing.
func (b *batch) guarded(id, probe string, probeArgs []any, sql string, args ...any) {
	b.writes = append(b.writes, write{sql: sql, args: args, id: id, probe: probe, probeArgs: probeArgs})
}

func (b *batch) skip(id, reason, detail string) {
	b.quarantine = append(b.quarantine, quarantineRow{id: id, reason: reason, detail: detail})
}

// writeBatch applies one page in one transaction: the rows, the quarantine and the checkpoint.
// The session setting keeps the source's updated_on instead of the import time.
func (im *Importer) writeBatch(ctx context.Context, b *batch, lastKey dynamo.Key, rep *Report) error {
	tx, err := im.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET LOCAL easycla.keep_updated_on = 'on'`); err != nil {
		return err
	}
	written := 0
	for _, w := range b.writes {
		if w.probe != "" {
			var reason string
			if err := tx.QueryRow(ctx, w.probe, w.probeArgs...).Scan(&reason); err != nil {
				return fmt.Errorf("probe %s: %w", firstWords(w.sql), err)
			}
			if reason != "" {
				b.quarantine = append(b.quarantine, quarantineRow{id: w.id, reason: reason})
				continue
			}
		}
		tag, err := tx.Exec(ctx, w.sql, w.args...)
		if err != nil {
			return fmt.Errorf("%s: %w", firstWords(w.sql), err)
		}
		if w.ifNoRow != "" && tag.RowsAffected() == 0 {
			b.quarantine = append(b.quarantine, quarantineRow{id: w.id, reason: w.ifNoRow})
			continue
		}
		written++
	}
	for _, q := range b.quarantine {
		if _, err := tx.Exec(ctx, `INSERT INTO import_quarantine (source_table, source_id, reason, detail, run_id)
			VALUES ($1, $2, $3, NULLIF($4, ''), $5::uuid)
			ON CONFLICT (source_table, source_id, reason) DO UPDATE SET detail = EXCLUDED.detail, run_id = EXCLUDED.run_id, created_on = NOW()`,
			b.source, q.id, q.reason, q.detail, im.runID); err != nil {
			return err
		}
	}
	var keyJSON any
	if lastKey != nil {
		plain := map[string]any{}
		if err := attributevalue.UnmarshalMap(lastKey, &plain); err != nil {
			return fmt.Errorf("checkpoint key: %w", err)
		}
		raw, _ := json.Marshal(plain)
		keyJSON = string(raw)
	}
	b.written = written
	imported := rep.Imported + int64(written)
	quarantined := rep.Quarantined + int64(len(b.quarantine))
	if _, err := tx.Exec(ctx, `INSERT INTO import_checkpoints (source_table, run_id, last_key, scanned, imported, quarantined, finished_on, updated_on)
		VALUES ($1, $2::uuid, $3::jsonb, $4, $5, $6, CASE WHEN $3::jsonb IS NULL THEN NOW() END, NOW())
		ON CONFLICT (source_table) DO UPDATE SET run_id = EXCLUDED.run_id, last_key = EXCLUDED.last_key, scanned = EXCLUDED.scanned,
		  imported = EXCLUDED.imported, quarantined = EXCLUDED.quarantined, finished_on = EXCLUDED.finished_on, updated_on = NOW()`,
		b.source, im.runID, keyJSON, rep.Scanned, imported, quarantined); err != nil {
		return fmt.Errorf("checkpoint: %w", err)
	}
	return tx.Commit(ctx)
}

// loadCheckpoint returns the key to continue from when the previous run stopped inside this table.
// A finished table starts again from the beginning: that is the incremental refresh.
func (im *Importer) loadCheckpoint(ctx context.Context, source string, rep *Report) (dynamo.Key, error) {
	if im.opts.DryRun {
		return nil, nil
	}
	var raw []byte
	var scanned, imported, quarantined int64
	err := im.pool.QueryRow(ctx,
		`SELECT last_key, scanned, imported, quarantined FROM import_checkpoints WHERE source_table = $1 AND finished_on IS NULL AND last_key IS NOT NULL`,
		source).Scan(&raw, &scanned, &imported, &quarantined)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	plain := map[string]any{}
	if err := json.Unmarshal(raw, &plain); err != nil {
		return nil, fmt.Errorf("stored checkpoint of %s: %w", source, err)
	}
	key, err := attributevalue.MarshalMap(plain)
	if err != nil {
		return nil, err
	}
	// json numbers come back as float64; DynamoDB keys are strings or numbers, keep numbers exact
	for k, v := range key {
		if n, ok := v.(*types.AttributeValueMemberN); ok {
			key[k] = &types.AttributeValueMemberN{Value: strings.TrimSuffix(n.Value, ".0")}
		}
	}
	rep.Scanned, rep.Imported, rep.Quarantined, rep.Resumed = scanned, imported, quarantined, true
	return key, nil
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
