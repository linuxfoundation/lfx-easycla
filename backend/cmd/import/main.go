// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

// Command import copies today's EasyCLA tables (DynamoDB, read only) into the easycla schema.
//
//	import [--stage dev] [--tables projects,users] [--clean] [--dry-run] [--limit N]
//
// Postgres comes from DATABASE_DSN or the DB_* variables; AWS from the standard environment
// (AWS_PROFILE, SSO, role or keys); the stage from --stage or EASYCLA_STAGE. No value is read
// from a file of this repository.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/db"
	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
	"github.com/linuxfoundation/lfx-easycla/backend/internal/importer"
)

func main() {
	stage := flag.String("stage", "", "source stage: dev or prod (default EASYCLA_STAGE)")
	tables := flag.String("tables", "", "comma-separated source tables in import order (default: all known)")
	clean := flag.Bool("clean", false, "empty the easycla tables first and import everything again")
	dryRun := flag.Bool("dry-run", false, "read and convert, write nothing")
	limit := flag.Int("limit", 0, "stop each table after this many rows (smoke test)")
	flag.Parse()
	if *clean && *dryRun {
		fmt.Fprintln(os.Stderr, "--clean cannot be combined with --dry-run")
		os.Exit(2)
	}

	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	reader, err := dynamo.New(ctx, *stage)
	if err != nil {
		log.Error("dynamodb", "err", err)
		os.Exit(1)
	}
	cfg, err := db.ConnConfigFromEnv()
	if err != nil {
		log.Error("database configuration", "err", err)
		os.Exit(1)
	}
	poolCfg, err := pgxpool.ParseConfig("")
	if err != nil {
		log.Error("pool configuration", "err", err)
		os.Exit(1)
	}
	poolCfg.ConnConfig = cfg
	poolCfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		log.Error("database", "err", err)
		os.Exit(1)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		log.Error("database ping", "err", err)
		os.Exit(1)
	}

	var names []string
	if *tables != "" {
		for _, t := range strings.Split(*tables, ",") {
			if t = strings.TrimSpace(t); t != "" {
				names = append(names, t)
			}
		}
	}
	opts := importer.Options{Stage: stageOf(*stage), Tables: names, Clean: *clean, DryRun: *dryRun, Limit: *limit}
	start := time.Now()
	reports, err := importer.New(reader, pool, log, opts).Run(ctx)
	for _, r := range reports {
		log.Info("table", "name", r.Table, "scanned", r.Scanned, "imported", r.Imported, "quarantined", r.Quarantined, "resumed", r.Resumed)
	}
	if err != nil {
		log.Error("import failed", "err", err, "elapsed", time.Since(start).Round(time.Millisecond).String())
		os.Exit(1)
	}
	log.Info("import done", "elapsed", time.Since(start).Round(time.Millisecond).String(), "dry_run", *dryRun, "clean", *clean)
}

func stageOf(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	return os.Getenv("EASYCLA_STAGE")
}
