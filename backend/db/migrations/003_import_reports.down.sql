-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

BEGIN;

CREATE OR REPLACE FUNCTION easycla.set_updated_on()
  RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
  IF current_setting('easycla.keep_updated_on', true) = 'on' THEN
    RETURN NEW;
  END IF;
  NEW.updated_on = NOW();
  RETURN NEW;
END;
$$;

DROP TABLE easycla.import_user_checks;
DROP TABLE easycla.import_control;
ALTER TABLE easycla.import_quarantine DROP COLUMN warning;
ALTER TABLE easycla.import_checkpoints DROP COLUMN report;
ALTER TABLE easycla.import_runs DROP COLUMN report;

COMMIT;
