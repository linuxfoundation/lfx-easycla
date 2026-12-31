-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

BEGIN;

ALTER TABLE easycla.cclas ADD COLUMN first_manager_requires_support BOOLEAN NOT NULL DEFAULT false;

SET LOCAL easycla.keep_updated_on = 'on';
UPDATE easycla.cclas AS c
SET first_manager_requires_support = true
WHERE EXISTS (
  SELECT 1 FROM easycla.import_quarantine q
  WHERE q.source_table IN ('dev/signatures:ccla', 'prod/signatures:ccla')
    AND q.source_id = c.id::text AND q.warning AND q.reason = 'manager has no LF account'
) AND NOT EXISTS (
  SELECT 1 FROM easycla.ccla_managers m WHERE m.ccla_id = c.id
);

COMMIT;
