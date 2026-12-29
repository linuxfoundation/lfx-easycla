// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

// Command import copies today's EasyCLA tables (DynamoDB, read only) into the easycla schema.
//
//	import [--stage dev] [--tables projects,users] [--limit N] [--dry-run]
//	import [--stage dev] [--clean] [--user-check-ttl 24h]
//	import --prepare-users --user-check-ttl 24h [--stage dev]
//
// Set the source with --stage or EASYCLA_STAGE and the standard AWS environment.
// A live run requires NATS_URL and either DATABASE_DSN or the DB_* variables.
// The command reads no configuration files from this repository.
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
	"github.com/linuxfoundation/lfx-easycla/backend/internal/platform"
)

func main() {
	stage := flag.String("stage", "", "source stage: dev or prod (default EASYCLA_STAGE)")
	tables := flag.String("tables", "", "comma-separated source tables in import order (default: all known)")
	clean := flag.Bool("clean", false, "empty the easycla tables first and import everything again")
	dryRun := flag.Bool("dry-run", false, "read and convert, write nothing")
	prepareUsers := flag.Bool("prepare-users", false, "precheck signer evidence without changing service tables (requires --user-check-ttl)")
	userCheckTTL := flag.Duration("user-check-ttl", 0, "reuse unchanged signer decisions for this long (1s to 24h, default fresh)")
	limit := flag.Int("limit", 0, "stop each table after this many rows (smoke test)")
	flag.Parse()
	if flag.NArg() != 0 || *limit < 0 || (*clean && (*limit != 0 || *tables != "")) {
		fmt.Fprintln(os.Stderr, "invalid arguments: --clean requires a full import, --limit must be non-negative")
		os.Exit(2)
	}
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
	var pool *pgxpool.Pool
	if !*dryRun {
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
		pool, err = pgxpool.NewWithConfig(ctx, poolCfg)
		if err != nil {
			log.Error("database", "err", err)
			os.Exit(1)
		}
		defer pool.Close()
		if err := pool.Ping(ctx); err != nil {
			log.Error("database ping", "err", err)
			os.Exit(1)
		}
	}
	var names []string
	if *tables != "" {
		for _, t := range strings.Split(*tables, ",") {
			names = append(names, strings.TrimSpace(t))
		}
	}
	opts := importer.Options{PrepareUsers: *prepareUsers, UserCheckTTL: *userCheckTTL, Stage: stageOf(*stage), Tables: names, Clean: *clean, DryRun: *dryRun, Limit: *limit}
	if url := os.Getenv("NATS_URL"); url != "" {
		client, err := platform.Connect(url)
		if err != nil {
			log.Error("platform", "err", err)
			os.Exit(1)
		}
		defer client.Close()
		opts.Directory = client
	} else if !*dryRun {
		log.Error("NATS_URL is required for a live import")
		os.Exit(2)
	} else {
		log.Warn("no NATS_URL: dry run cannot verify accounts or projects")
	}
	start := time.Now()
	reports, err := importer.New(reader, pool, log, opts).Run(ctx)
	for _, r := range reports {
		log.Info("table", "report", r)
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
