// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/db"
	"github.com/linuxfoundation/lfx-easycla/backend/internal/diagnostic"
	"github.com/linuxfoundation/lfx-easycla/backend/internal/dynamo"
	"github.com/linuxfoundation/lfx-easycla/backend/internal/importer"
)

func main() {
	stage := flag.String("stage", os.Getenv("EASYCLA_STAGE"), "source stage: dev or prod")
	inventory := flag.String("document-keys", "", "file with one transferred PDF object key per line")
	review := flag.String("envelope-review", "", "private JSON file of agreements with unresolved DocuSign envelopes")
	unchanged := flag.Bool("require-unchanged", false, "require an incremental replay with no service row changes")
	flag.Parse()
	if flag.NArg() != 0 || (*stage != "dev" && *stage != "prod") {
		fmt.Fprintln(os.Stderr, "select dev or prod with --stage or EASYCLA_STAGE")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	err := run(ctx, *stage, *inventory, *review, *unchanged, os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, stage, path, review string, unchanged bool, out io.Writer) error {
	var inputs importer.VerificationInputs
	if path != "" {
		f, err := os.Open(path)
		if err != nil {
			return fmt.Errorf("cannot open document inventory")
		}
		inputs.DocumentKeys, err = readKeys(f)
		_ = f.Close()
		if err != nil {
			return fmt.Errorf("cannot read document inventory")
		}
	}
	if review != "" {
		f, err := os.Open(review)
		if err != nil {
			return fmt.Errorf("cannot open envelope review")
		}
		defer func() { _ = f.Close() }()
		inputs.EnvelopeReview = f
	}
	source, err := dynamo.New(ctx, stage)
	if err != nil {
		return diagnostic.Safe(err, "cannot configure DynamoDB")
	}
	cfg, err := db.ConnConfigFromEnv()
	if err != nil {
		return diagnostic.Safe(err, "cannot configure Postgres")
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return fmt.Errorf("cannot connect to Postgres")
	}
	defer func() { _ = conn.Close(context.Background()) }()
	report, err := importer.Verify(ctx, conn, source, stage, &inputs)
	if err != nil {
		return fmt.Errorf("verification incomplete: %w", diagnostic.Safe(err, "check source access and database connection"))
	}
	return writeReport(out, report, unchanged)
}

func readKeys(r io.Reader) (map[string]bool, error) {
	keys := map[string]bool{}
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		if k := scanner.Text(); k != "" {
			keys[k] = true
		}
	}
	return keys, scanner.Err()
}

func writeReport(out io.Writer, report *importer.Verification, unchanged bool) error {
	if unchanged {
		if report.Mode != "incremental" {
			report.Differences["expected incremental replay"] = 1
		}
		for name, p := range report.Passes {
			if n := p.Changes.Inserted + p.Changes.Updated + p.Changes.Deleted; n > 0 {
				report.Differences[name+": replay changes"] = n
			}
		}
	}
	if err := json.NewEncoder(out).Encode(report); err != nil {
		return err
	}
	if len(report.Differences) > 0 {
		return fmt.Errorf("verification found differences")
	}
	return nil
}
