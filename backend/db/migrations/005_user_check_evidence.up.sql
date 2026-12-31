-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

-- NULL means an older decision whose matching method was not recorded.
ALTER TABLE easycla.import_user_checks
  ADD COLUMN github_only BOOLEAN CHECK (NOT github_only OR verdict = 'matched');
