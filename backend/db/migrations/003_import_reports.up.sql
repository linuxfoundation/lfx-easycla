-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

BEGIN;

CREATE TABLE easycla.import_control (
  singleton BOOLEAN PRIMARY KEY DEFAULT true CHECK (singleton),
  cutover_on TIMESTAMPTZ
);
INSERT INTO easycla.import_control DEFAULT VALUES;

-- Optional checkpoint for the rate-limited LF username checks. No account data.
CREATE TABLE easycla.import_user_checks (
  source_id UUID PRIMARY KEY,
  input_hash BYTEA NOT NULL,
  verdict TEXT NOT NULL CHECK (verdict IN ('matched', 'missing', 'mismatch')),
  checked_on TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

ALTER TABLE easycla.import_runs ADD COLUMN report JSONB;
ALTER TABLE easycla.import_checkpoints ADD COLUMN report JSONB;
ALTER TABLE easycla.import_quarantine ADD COLUMN warning BOOLEAN NOT NULL DEFAULT false;

-- Suppress unchanged upserts only in the importer. Missing dates use the time
-- of the first insert. A replay must not turn them into a new modification.
CREATE OR REPLACE FUNCTION easycla.set_updated_on()
  RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
  IF current_setting('easycla.keep_updated_on', true) = 'on' THEN
    IF NEW.created_on = NOW() THEN NEW.created_on := OLD.created_on; END IF;
    IF NEW.updated_on = NOW() THEN NEW.updated_on := OLD.updated_on; END IF;
    IF NEW IS NOT DISTINCT FROM OLD THEN RETURN NULL; END IF;
    RETURN NEW;
  END IF;
  NEW.updated_on = NOW();
  RETURN NEW;
END;
$$;

COMMIT;
