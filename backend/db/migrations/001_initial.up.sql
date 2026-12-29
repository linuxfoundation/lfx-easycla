-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT
-- ============================================
-- Migration: EasyCLA Schema — Initial
-- Source: cla-prod-* DynamoDB tables
-- Design: docs/rewrite/04-data-design.md
-- ============================================

CREATE SCHEMA IF NOT EXISTS easycla;

BEGIN;

SET LOCAL search_path TO easycla, public;

-- SCHEMA public keeps pgcrypto resolvable for every service on the shared instance.
CREATE EXTENSION IF NOT EXISTS "pgcrypto" SCHEMA public;

-- ============================================
-- Trigger: set updated_on on every UPDATE
-- The import keeps the source's time: SET LOCAL easycla.keep_updated_on = 'on'.
-- ============================================
CREATE OR REPLACE FUNCTION set_updated_on()
  RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
  IF current_setting('easycla.keep_updated_on', true) = 'on' THEN
    RETURN NEW;
  END IF;
  NEW.updated_on = NOW();
  RETURN NEW;
END;
$$;

-- ============================================
-- TABLE: cla_groups
-- Source: cla-prod-projects
-- ============================================
CREATE TABLE IF NOT EXISTS cla_groups (
  id                     UUID         PRIMARY KEY,
  name                   TEXT         NOT NULL,
  description            TEXT,
  foundation_project_uid UUID,
  legacy_foundation_sfid TEXT,
  icla_enabled           BOOLEAN      NOT NULL DEFAULT true,
  ccla_enabled           BOOLEAN      NOT NULL DEFAULT true,
  ccla_requires_icla     BOOLEAN      NOT NULL DEFAULT false,
  live                   BOOLEAN      NOT NULL DEFAULT false,
  template_id            UUID,
  note                   TEXT,
  created_on             TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  updated_on             TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

-- ============================================
-- TABLE: cla_group_documents
-- Source: cla-prod-projects (project_individual_documents, project_corporate_documents)
-- One row per document of a CLA Group. A template applied again adds a document with the same version; the newest one is current.
-- ============================================
CREATE TABLE IF NOT EXISTS cla_group_documents (
  id                UUID         PRIMARY KEY,
  cla_group_id      UUID         NOT NULL REFERENCES cla_groups(id) ON DELETE CASCADE,
  cla_type          VARCHAR(20)  NOT NULL,                  -- icla | ccla
  major_version     INTEGER      NOT NULL,
  minor_version     INTEGER      NOT NULL DEFAULT 0,
  name              TEXT,
  content_type      TEXT,
  file_id           TEXT,
  storage_key       TEXT,
  author_name       TEXT,
  legal_entity_name TEXT,
  preamble          TEXT,
  tabs              JSONB,
  created_on        TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  updated_on        TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  CONSTRAINT cla_group_documents_type_check CHECK (cla_type IN ('icla', 'ccla'))
);

-- ============================================
-- TABLE: cla_group_projects
-- Source: cla-prod-projects-cla-groups
-- A project belongs to at most one CLA Group. project_uid is the v2 project uid;
-- it is empty only until the import has mapped the legacy id.
-- ============================================
CREATE TABLE IF NOT EXISTS cla_group_projects (
  id                  UUID         PRIMARY KEY,
  cla_group_id        UUID         NOT NULL REFERENCES cla_groups(id) ON DELETE CASCADE,
  project_uid         UUID         UNIQUE,
  legacy_project_sfid TEXT         UNIQUE,
  is_foundation       BOOLEAN      NOT NULL DEFAULT false,
  note                TEXT,
  created_on          TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  updated_on          TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  CONSTRAINT cla_group_projects_id_check CHECK (project_uid IS NOT NULL OR legacy_project_sfid IS NOT NULL)
);

-- ============================================
-- TABLE: cla_group_maintainers
-- New in M5: the CLA Maintainers of a CLA Group, by LF username.
-- ============================================
CREATE TABLE IF NOT EXISTS cla_group_maintainers (
  cla_group_id UUID         NOT NULL REFERENCES cla_groups(id) ON DELETE CASCADE,
  username     TEXT         NOT NULL,
  added_by     TEXT,
  created_on   TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  updated_on   TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  PRIMARY KEY (cla_group_id, username)
);

-- ============================================
-- TABLE: github_organizations
-- Source: cla-prod-github-orgs
-- ============================================
CREATE TABLE IF NOT EXISTS github_organizations (
  id                        UUID         PRIMARY KEY,
  name                      TEXT         NOT NULL,
  installation_id           BIGINT,
  project_uid               UUID,
  legacy_project_sfid       TEXT,
  foundation_project_uid    UUID,
  legacy_foundation_sfid    TEXT,
  enabled                   BOOLEAN      NOT NULL DEFAULT true,
  auto_enabled              BOOLEAN      NOT NULL DEFAULT false,
  auto_enabled_cla_group_id UUID         REFERENCES cla_groups(id) ON DELETE SET NULL,
  branch_protection_enabled BOOLEAN      NOT NULL DEFAULT false,
  skip_cla                  JSONB,
  enable_co_authors         JSONB,
  note                      TEXT,
  created_on                TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  updated_on                TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

-- ============================================
-- TABLE: gitlab_groups
-- Source: cla-prod-gitlab-orgs
-- The OAuth token of the group is not stored here (see the design document).
-- ============================================
CREATE TABLE IF NOT EXISTS gitlab_groups (
  id                        UUID         PRIMARY KEY,
  external_group_id         BIGINT       UNIQUE,
  name                      TEXT         NOT NULL,
  full_path                 TEXT,
  url                       TEXT,
  project_uid               UUID,
  legacy_project_sfid       TEXT,
  foundation_project_uid    UUID,
  legacy_foundation_sfid    TEXT,
  enabled                   BOOLEAN      NOT NULL DEFAULT true,
  auto_enabled              BOOLEAN      NOT NULL DEFAULT false,
  auto_enabled_cla_group_id UUID         REFERENCES cla_groups(id) ON DELETE SET NULL,
  branch_protection_enabled BOOLEAN      NOT NULL DEFAULT false,
  note                      TEXT,
  created_on                TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  updated_on                TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

-- ============================================
-- TABLE: gerrit_instances
-- Source: cla-prod-gerrit-instances
-- ============================================
CREATE TABLE IF NOT EXISTS gerrit_instances (
  id                  UUID         PRIMARY KEY,
  cla_group_id        UUID         NOT NULL REFERENCES cla_groups(id) ON DELETE CASCADE,
  name                TEXT         NOT NULL,
  url                 TEXT,
  icla_group_id       TEXT,
  icla_group_name     TEXT,
  ccla_group_id       TEXT,
  ccla_group_name     TEXT,
  project_uid         UUID,
  legacy_project_sfid TEXT,
  created_on          TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  updated_on          TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

-- ============================================
-- TABLE: repositories
-- Source: cla-prod-repositories
-- ============================================
CREATE TABLE IF NOT EXISTS repositories (
  id                  UUID         PRIMARY KEY,
  cla_group_id        UUID         REFERENCES cla_groups(id) ON DELETE SET NULL,
  provider            VARCHAR(20)  NOT NULL,                -- github | gitlab
  external_id         BIGINT,
  organization_name   TEXT         NOT NULL,
  name                TEXT         NOT NULL,
  full_path           TEXT,
  url                 TEXT,
  project_uid         UUID,
  legacy_project_sfid TEXT,
  enabled             BOOLEAN      NOT NULL DEFAULT true,
  is_remote_deleted   BOOLEAN      NOT NULL DEFAULT false,
  was_cla_enforced    BOOLEAN      NOT NULL DEFAULT false,
  note                TEXT,
  created_on          TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  updated_on          TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  CONSTRAINT repositories_provider_check CHECK (provider IN ('github', 'gitlab'))
);

-- ============================================
-- TABLE: users
-- Source: cla-prod-users
-- A contributor. username is the LF username; an imported contributor who never
-- signed in with the LF account has none yet. It is not unique yet: today's
-- data repeats some usernames (see the design document).
-- ============================================
CREATE TABLE IF NOT EXISTS users (
  id         UUID         PRIMARY KEY,
  username   TEXT,
  name       TEXT,
  note       TEXT,
  created_on TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  updated_on TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

-- ============================================
-- TABLE: user_identities
-- Source: cla-prod-users (user_github_id, user_github_username, user_gitlab_id, user_gitlab_username)
-- proven_on is set when the account was proven by a login with that provider.
-- ============================================
CREATE TABLE IF NOT EXISTS user_identities (
  id          UUID         PRIMARY KEY,
  user_id     UUID         NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  provider    VARCHAR(20)  NOT NULL,                        -- github | gitlab
  external_id BIGINT       NOT NULL,
  login       TEXT,
  proven_on   TIMESTAMPTZ,
  created_on  TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  updated_on  TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  UNIQUE (user_id, provider, external_id),
  CONSTRAINT user_identities_provider_check CHECK (provider IN ('github', 'gitlab'))
);

-- ============================================
-- TABLE: user_emails
-- Source: cla-prod-users (user_emails, lf_email)
-- email is stored in lower case.
-- ============================================
CREATE TABLE IF NOT EXISTS user_emails (
  user_id     UUID         NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  email       TEXT         NOT NULL,
  is_lf_email BOOLEAN      NOT NULL DEFAULT false,
  created_on  TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  updated_on  TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  PRIMARY KEY (user_id, email),
  CONSTRAINT user_emails_lower_check CHECK (email = lower(email))
);

-- ============================================
-- TABLE: signing_entities
-- Source: cla-prod-companies
-- The name a company signs under, its link to the platform's b2b_org and the
-- stored sanctions gate. Not a company object: roles and profile are the platform's.
-- ============================================
CREATE TABLE IF NOT EXISTS signing_entities (
  id                  UUID         PRIMARY KEY,
  b2b_org_uid         TEXT,
  name                TEXT         NOT NULL,
  signing_entity_name TEXT         NOT NULL,
  is_sanctioned       BOOLEAN      NOT NULL DEFAULT false,
  sanction_origin     TEXT,
  sanctioned_on       TIMESTAMPTZ,
  legacy_external_id  TEXT,
  note                TEXT,
  created_on          TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  updated_on          TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

-- ============================================
-- TABLE: cclas
-- Source: cla-prod-signatures (signature_type = 'ccla', signed)
-- A signed corporate CLA of one signing entity for one CLA Group.
-- signing_entity_name is the name as it was signed.
-- ============================================
CREATE TABLE IF NOT EXISTS cclas (
  id                     UUID         PRIMARY KEY,
  cla_group_id           UUID         NOT NULL REFERENCES cla_groups(id),
  signing_entity_id      UUID         NOT NULL REFERENCES signing_entities(id),
  document_major_version INTEGER,
  document_minor_version INTEGER,
  signed_on              TIMESTAMPTZ,
  signing_entity_name    TEXT,
  signatory_name         TEXT,
  signer_docusign_name   TEXT,
  docusign_envelope_id   TEXT,
  signed_document_key    TEXT,
  signing_request_id     UUID,
  approved               BOOLEAN      NOT NULL,
  auto_create_ecla       BOOLEAN      NOT NULL DEFAULT false,
  embargo_acked          BOOLEAN,
  invalidated_on         TIMESTAMPTZ,
  invalidated_by         TEXT,
  invalidation_reason    TEXT,
  invalidation_note      TEXT,
  created_on_is_approximate BOOLEAN   NOT NULL DEFAULT false,
  note                   TEXT,
  created_on             TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  updated_on             TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  UNIQUE (id, cla_group_id)
);

-- ============================================
-- TABLE: ccla_managers
-- Source: cla-prod-signatures (signature_acl of a CCLA row)
-- ============================================
CREATE TABLE IF NOT EXISTS ccla_managers (
  ccla_id    UUID         NOT NULL REFERENCES cclas(id) ON DELETE CASCADE,
  username   TEXT         NOT NULL,
  added_by   TEXT,
  created_on TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  updated_on TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  PRIMARY KEY (ccla_id, username)
);

-- ============================================
-- TABLE: ccla_manager_requests
-- Source: cla-prod-cla-manager-requests
-- ============================================
CREATE TABLE IF NOT EXISTS ccla_manager_requests (
  id                 UUID         PRIMARY KEY,
  cla_group_id       UUID         NOT NULL REFERENCES cla_groups(id) ON DELETE CASCADE,
  signing_entity_id  UUID         NOT NULL REFERENCES signing_entities(id),
  ccla_id            UUID         REFERENCES cclas(id) ON DELETE SET NULL,
  requester_username TEXT         NOT NULL,
  requester_name     TEXT,
  requester_email    TEXT,
  status             VARCHAR(20)  NOT NULL DEFAULT 'pending',   -- pending | approved | denied
  created_on         TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  updated_on         TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  CONSTRAINT ccla_manager_requests_status_check CHECK (status IN ('pending', 'approved', 'denied'))
);

-- ============================================
-- TABLE: approval_list_entries
-- Source: cla-prod-approvals
-- One row per entry of a CCLA's approval list. A removed entry stays as history.
-- ============================================
CREATE TABLE IF NOT EXISTS approval_list_entries (
  id         UUID         PRIMARY KEY,
  ccla_id    UUID         NOT NULL REFERENCES cclas(id) ON DELETE CASCADE,
  criteria   VARCHAR(20)  NOT NULL,   -- email | email_domain | github_username | github_org | gitlab_username | gitlab_org
  value      TEXT         NOT NULL,
  active     BOOLEAN      NOT NULL,
  added_on   TIMESTAMPTZ,
  removed_on TIMESTAMPTZ,
  note       TEXT,
  created_on TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  updated_on TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  CONSTRAINT approval_list_entries_criteria_check
    CHECK (criteria IN ('email', 'email_domain', 'github_username', 'github_org', 'gitlab_username', 'gitlab_org'))
);

-- ============================================
-- TABLE: signatures
-- Source: cla-prod-signatures (signature_type = 'cla' or 'ecla', signed)
-- An ICLA, or an employee's acknowledgement under a CCLA. The signer_* columns
-- are the identity as it was recorded when the row was signed.
-- ============================================
CREATE TABLE IF NOT EXISTS signatures (
  id                        UUID         PRIMARY KEY,
  kind                      VARCHAR(20)  NOT NULL,           -- icla | acknowledgement
  cla_group_id              UUID         NOT NULL REFERENCES cla_groups(id),
  ccla_id                   UUID,
  user_id                   UUID         NOT NULL REFERENCES users(id),
  document_major_version    INTEGER,
  document_minor_version    INTEGER,
  signed_on                 TIMESTAMPTZ,
  signed_via                VARCHAR(20),                     -- github | gitlab | gerrit
  docusign_envelope_id      TEXT,
  signed_document_key       TEXT,
  signing_request_id        UUID,
  approved                  BOOLEAN      NOT NULL,
  embargo_acked             BOOLEAN,
  signer_username           TEXT,
  signer_name               TEXT,
  signer_docusign_name      TEXT,
  signer_email              TEXT,
  signer_github_id          BIGINT,
  signer_github_username    TEXT,
  signer_gitlab_username    TEXT,
  invalidated_on            TIMESTAMPTZ,
  invalidated_by            TEXT,
  invalidation_reason       TEXT,
  invalidation_note         TEXT,
  created_on_is_approximate BOOLEAN      NOT NULL DEFAULT false,
  note                      TEXT,
  created_on                TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  updated_on                TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  CONSTRAINT signatures_kind_check CHECK (kind IN ('icla', 'acknowledgement')),
  CONSTRAINT signatures_via_check  CHECK (signed_via IS NULL OR signed_via IN ('github', 'gitlab', 'gerrit')),
  CONSTRAINT signatures_ccla_check
    CHECK ((kind = 'icla' AND ccla_id IS NULL) OR (kind = 'acknowledgement' AND ccla_id IS NOT NULL)),
  CONSTRAINT signatures_ccla_fkey FOREIGN KEY (ccla_id, cla_group_id) REFERENCES cclas (id, cla_group_id)
);

-- ============================================
-- TABLE: signing_requests
-- An ICLA or CCLA that was started in DocuSign and is not signed yet.
-- Not filled by the import (see the design document).
-- ============================================
CREATE TABLE IF NOT EXISTS signing_requests (
  id                     UUID         PRIMARY KEY DEFAULT gen_random_uuid(),
  kind                   VARCHAR(20)  NOT NULL,              -- icla | ccla
  cla_group_id           UUID         NOT NULL REFERENCES cla_groups(id) ON DELETE CASCADE,
  user_id                UUID         NOT NULL REFERENCES users(id),
  signing_entity_id      UUID         REFERENCES signing_entities(id),
  signatory_name         TEXT,
  signatory_email        TEXT,
  document_major_version INTEGER,
  document_minor_version INTEGER,
  docusign_envelope_id   TEXT         UNIQUE,
  status                 VARCHAR(20)  NOT NULL DEFAULT 'open',   -- open | completed | declined | voided | expired
  signed_via             VARCHAR(20),                             -- github | gitlab | gerrit
  return_url             TEXT,
  created_on             TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  updated_on             TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  CONSTRAINT signing_requests_kind_check   CHECK (kind IN ('icla', 'ccla')),
  CONSTRAINT signing_requests_status_check CHECK (status IN ('open', 'completed', 'declined', 'voided', 'expired')),
  CONSTRAINT signing_requests_via_check    CHECK (signed_via IS NULL OR signed_via IN ('github', 'gitlab', 'gerrit')),
  CONSTRAINT signing_requests_entity_check CHECK (kind = 'icla' OR signing_entity_id IS NOT NULL)
);

ALTER TABLE signatures ADD CONSTRAINT signatures_request_fkey FOREIGN KEY (signing_request_id) REFERENCES signing_requests(id) ON DELETE SET NULL;
ALTER TABLE cclas      ADD CONSTRAINT cclas_request_fkey      FOREIGN KEY (signing_request_id) REFERENCES signing_requests(id) ON DELETE SET NULL;

-- ============================================
-- TABLE: activity_events
-- Source: cla-prod-events
-- History. It keeps the names as they were and refers to other rows without
-- foreign keys, so it survives their deletion. Legacy ids live only in "legacy".
-- ============================================
CREATE TABLE IF NOT EXISTS activity_events (
  id                UUID         PRIMARY KEY,
  event_type        TEXT         NOT NULL,
  occurred_on       TIMESTAMPTZ  NOT NULL,
  actor_user_id     UUID,
  actor_username    TEXT,
  actor_name        TEXT,
  cla_group_id      UUID,
  cla_group_name    TEXT,
  project_uid       UUID,
  project_name      TEXT,
  signing_entity_id UUID,
  company_name      TEXT,
  summary           TEXT,
  data              TEXT,
  contains_pii      BOOLEAN      NOT NULL DEFAULT false,
  legacy            JSONB,
  created_on        TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  updated_on        TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

-- ============================================
-- Triggers
-- ============================================
CREATE TRIGGER set_updated_on BEFORE UPDATE ON cla_groups            FOR EACH ROW EXECUTE FUNCTION set_updated_on();
CREATE TRIGGER set_updated_on BEFORE UPDATE ON cla_group_documents   FOR EACH ROW EXECUTE FUNCTION set_updated_on();
CREATE TRIGGER set_updated_on BEFORE UPDATE ON cla_group_projects    FOR EACH ROW EXECUTE FUNCTION set_updated_on();
CREATE TRIGGER set_updated_on BEFORE UPDATE ON cla_group_maintainers FOR EACH ROW EXECUTE FUNCTION set_updated_on();
CREATE TRIGGER set_updated_on BEFORE UPDATE ON github_organizations  FOR EACH ROW EXECUTE FUNCTION set_updated_on();
CREATE TRIGGER set_updated_on BEFORE UPDATE ON gitlab_groups         FOR EACH ROW EXECUTE FUNCTION set_updated_on();
CREATE TRIGGER set_updated_on BEFORE UPDATE ON gerrit_instances      FOR EACH ROW EXECUTE FUNCTION set_updated_on();
CREATE TRIGGER set_updated_on BEFORE UPDATE ON repositories          FOR EACH ROW EXECUTE FUNCTION set_updated_on();
CREATE TRIGGER set_updated_on BEFORE UPDATE ON users                 FOR EACH ROW EXECUTE FUNCTION set_updated_on();
CREATE TRIGGER set_updated_on BEFORE UPDATE ON user_identities       FOR EACH ROW EXECUTE FUNCTION set_updated_on();
CREATE TRIGGER set_updated_on BEFORE UPDATE ON user_emails           FOR EACH ROW EXECUTE FUNCTION set_updated_on();
CREATE TRIGGER set_updated_on BEFORE UPDATE ON signing_entities      FOR EACH ROW EXECUTE FUNCTION set_updated_on();
CREATE TRIGGER set_updated_on BEFORE UPDATE ON cclas                 FOR EACH ROW EXECUTE FUNCTION set_updated_on();
CREATE TRIGGER set_updated_on BEFORE UPDATE ON ccla_managers         FOR EACH ROW EXECUTE FUNCTION set_updated_on();
CREATE TRIGGER set_updated_on BEFORE UPDATE ON ccla_manager_requests FOR EACH ROW EXECUTE FUNCTION set_updated_on();
CREATE TRIGGER set_updated_on BEFORE UPDATE ON approval_list_entries FOR EACH ROW EXECUTE FUNCTION set_updated_on();
CREATE TRIGGER set_updated_on BEFORE UPDATE ON signatures            FOR EACH ROW EXECUTE FUNCTION set_updated_on();
CREATE TRIGGER set_updated_on BEFORE UPDATE ON signing_requests      FOR EACH ROW EXECUTE FUNCTION set_updated_on();
CREATE TRIGGER set_updated_on BEFORE UPDATE ON activity_events       FOR EACH ROW EXECUTE FUNCTION set_updated_on();

-- ============================================
-- Indexes
-- ============================================

-- CLA Groups and projects
CREATE INDEX IF NOT EXISTS idx_cla_groups_foundation        ON cla_groups(foundation_project_uid) WHERE foundation_project_uid IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_cla_group_projects_group     ON cla_group_projects(cla_group_id);
CREATE INDEX IF NOT EXISTS idx_cla_group_documents_group  ON cla_group_documents(cla_group_id, cla_type, major_version DESC, minor_version DESC, created_on DESC);

-- Repositories: the PR check starts from the provider's repository id
CREATE UNIQUE INDEX IF NOT EXISTS uq_github_organizations_name ON github_organizations(lower(name));
CREATE INDEX IF NOT EXISTS idx_github_organizations_foundation ON github_organizations(foundation_project_uid) WHERE foundation_project_uid IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_gitlab_groups_foundation    ON gitlab_groups(foundation_project_uid) WHERE foundation_project_uid IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_github_organizations_installation ON github_organizations(installation_id) WHERE installation_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_gerrit_instances_group       ON gerrit_instances(cla_group_id);
CREATE INDEX IF NOT EXISTS idx_repositories_external        ON repositories(provider, external_id) WHERE external_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_repositories_group           ON repositories(cla_group_id) WHERE cla_group_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_repositories_organization    ON repositories(provider, lower(organization_name));

-- Users: found by LF username, by provider account and by e-mail address
CREATE INDEX IF NOT EXISTS idx_users_username            ON users(lower(username)) WHERE username IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_user_identities_external     ON user_identities(provider, external_id);
CREATE INDEX IF NOT EXISTS idx_user_identities_login        ON user_identities(provider, lower(login)) WHERE login IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_user_emails_email            ON user_emails(email);

-- Companies
CREATE INDEX IF NOT EXISTS idx_signing_entities_b2b_org     ON signing_entities(b2b_org_uid) WHERE b2b_org_uid IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_cclas_group                  ON cclas(cla_group_id);
CREATE INDEX IF NOT EXISTS idx_cclas_entity                 ON cclas(signing_entity_id);
CREATE INDEX IF NOT EXISTS idx_ccla_managers_username       ON ccla_managers(lower(username));
CREATE INDEX IF NOT EXISTS idx_ccla_manager_requests_ccla   ON ccla_manager_requests(ccla_id) WHERE ccla_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_ccla_manager_requests_entity ON ccla_manager_requests(signing_entity_id, cla_group_id);

-- Approval lists: the PR check asks which CCLAs approve an e-mail address, a domain or an account
CREATE INDEX IF NOT EXISTS idx_approval_list_entries_ccla   ON approval_list_entries(ccla_id);
CREATE INDEX IF NOT EXISTS idx_approval_list_entries_value  ON approval_list_entries(criteria, lower(value)) WHERE active;

-- Signatures: the PR check asks for a user's approved rows in one CLA Group
CREATE INDEX IF NOT EXISTS idx_signatures_group_user        ON signatures(cla_group_id, user_id) WHERE approved;
CREATE INDEX IF NOT EXISTS idx_signatures_user              ON signatures(user_id);
CREATE INDEX IF NOT EXISTS idx_signatures_ccla              ON signatures(ccla_id) WHERE ccla_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_signatures_envelope          ON signatures(docusign_envelope_id) WHERE docusign_envelope_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS uq_signatures_request ON signatures(signing_request_id) WHERE signing_request_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS uq_cclas_request      ON cclas(signing_request_id) WHERE signing_request_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS uq_signing_requests_open ON signing_requests(cla_group_id, user_id, kind, COALESCE(signing_entity_id, '00000000-0000-0000-0000-000000000000')) WHERE status = 'open';

-- Activity: read per CLA Group, and per signing entity within a CLA Group, newest first
CREATE INDEX IF NOT EXISTS idx_activity_events_group        ON activity_events(cla_group_id, occurred_on DESC) WHERE cla_group_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_activity_events_entity       ON activity_events(signing_entity_id, cla_group_id, occurred_on DESC) WHERE signing_entity_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_activity_events_type         ON activity_events(event_type, occurred_on DESC);

COMMIT;
