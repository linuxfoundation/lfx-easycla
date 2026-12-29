-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT
--
-- 002: bookkeeping of the import from today's EasyCLA (DynamoDB).
-- These tables exist only until the switch; they hold no data of the service itself.

BEGIN;

SET LOCAL search_path TO easycla, public;

-- One row per run of the import command.
CREATE TABLE IF NOT EXISTS import_runs (
  id          UUID         PRIMARY KEY DEFAULT gen_random_uuid(),
  stage       TEXT         NOT NULL,                       -- dev | prod
  mode        VARCHAR(20)  NOT NULL,                       -- incremental | clean | dry-run
  tables      TEXT[]       NOT NULL,
  status      VARCHAR(20)  NOT NULL DEFAULT 'running',     -- running | done | failed
  started_on  TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  finished_on TIMESTAMPTZ,
  note        TEXT,
  CONSTRAINT import_runs_mode_check   CHECK (mode IN ('incremental', 'clean', 'dry-run')),
  CONSTRAINT import_runs_status_check CHECK (status IN ('running', 'done', 'failed'))
);

-- Where the scan of a source table stands. last_key is DynamoDB's LastEvaluatedKey;
-- a run that stops in the middle of a table continues from it.
CREATE TABLE IF NOT EXISTS import_checkpoints (
  source_table TEXT         PRIMARY KEY,
  run_id       UUID         REFERENCES import_runs(id) ON DELETE SET NULL,
  last_key     JSONB,
  scanned      BIGINT       NOT NULL DEFAULT 0,
  imported     BIGINT       NOT NULL DEFAULT 0,
  quarantined  BIGINT       NOT NULL DEFAULT 0,
  finished_on  TIMESTAMPTZ,
  updated_on   TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

-- A source row that is not imported, by id and reason. Never a copy of the row.
CREATE TABLE IF NOT EXISTS import_quarantine (
  source_table TEXT         NOT NULL,
  source_id    TEXT         NOT NULL,
  reason       TEXT         NOT NULL,
  detail       TEXT,
  run_id       UUID         REFERENCES import_runs(id) ON DELETE SET NULL,
  created_on   TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  PRIMARY KEY (source_table, source_id, reason)
);

COMMIT;
