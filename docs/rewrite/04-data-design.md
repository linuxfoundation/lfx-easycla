<!-- Copyright The Linux Foundation and each contributor to LFX. -->
<!-- SPDX-License-Identifier: MIT -->

# EasyCLA rewrite — 04: Data design

Status: first draft, for the EasyCLA team. Reviewer: mlehotskylf. The users and identity part stays a draft until the architecture review.
Related: [01-route-list.md](./01-route-list.md), [02-authorization-model.md](./02-authorization-model.md), [03-data-inventory.md](./03-data-inventory.md), [001_initial.up.sql](../../backend/db/migrations/001_initial.up.sql)

The Postgres schema of the new service, and how every attribute of today's DynamoDB tables maps to it. It is the second step of the schema task ([lfx-self-serve#7656](https://github.com/linuxfoundation/lfx-self-serve/issues/7656)). The numbers come from [03](./03-data-inventory.md) and from one more read-only count of the production tables on 2026-12-23. The import itself is its own task ([lfx-self-serve#7657](https://github.com/linuxfoundation/lfx-self-serve/issues/7657)); this document only says what it has to do.

## Conventions

Taken from the migrations of Crowdfunding and Mentorship.

- One schema, `easycla`, on the platform's shared Postgres instance. Numbered SQL migrations in `backend/db/migrations`. An applied migration is never edited.
- `UUID` primary keys. Today's ids are kept. A row without an id of its own gets a `uuid5` of its natural key, so a second import run produces the same id.
- `created_on` and `updated_on` on every table, with the `set_updated_on` trigger. One difference from the two rewrites: the import switches the trigger off for its own transactions (`SET LOCAL easycla.keep_updated_on = 'on'`), so a second run keeps the modification time of the source instead of the time of the import.
- `TIMESTAMPTZ` for every time, `TEXT` for free text, `VARCHAR(20)` with a named `CHECK` for a fixed set of values, `JSONB` only for a structure that is stored and returned as a whole.
- A column that decides whether a row counts (`approved`, `active`) has no default: every writer states it.
- A v1 id is never a key. Where the import needs one to map a row, it is in a column that starts with `legacy_`. In `activity_events` it is in the `legacy` JSON.
- The migration was run on Postgres 18, up and down, and its checks were tested: valid rows are accepted and wrong ones are refused.

## Tables

```mermaid
erDiagram
    cla_groups ||--o{ cla_group_documents : "versions of its texts"
    cla_groups ||--o{ cla_group_projects : "its projects"
    cla_groups ||--o{ cla_group_maintainers : "CLA Maintainers"
    cla_groups ||--o{ repositories : covers
    cla_groups ||--o{ gerrit_instances : covers
    cla_groups ||--o{ cclas : "signed for"
    cla_groups ||--o{ signatures : "signed for"
    signing_entities ||--o{ cclas : signs
    cclas ||--o{ ccla_managers : "CLA Managers"
    cclas ||--o{ approval_list_entries : "approval list"
    cclas ||--o{ signatures : "acknowledgements"
    cclas ||--o{ ccla_manager_requests : "requests"
    users ||--o{ user_identities : "GitHub, GitLab"
    users ||--o{ user_emails : addresses
    users ||--o{ signatures : signs
    users ||--o{ signing_requests : starts
```

| Table | What one row is | Filled from |
|---|---|---|
| `cla_groups` | A CLA Group | `projects` |
| `cla_group_documents` | One document of a CLA Group; a template applied again adds one with the same version, the newest is current; its id is a `uuid5` of group, type, version and creation date | the two document lists inside a `projects` row |
| `cla_group_projects` | A project of a CLA Group | `projects-cla-groups` |
| `cla_group_maintainers` | A CLA Maintainer of a CLA Group | new in M5 |
| `github_organizations` | A connected GitHub organization, listed by its foundation (`foundation_project_uid`); each repository carries its CLA Group | `github-orgs` |
| `gitlab_groups` | A connected GitLab group | `gitlab-orgs` |
| `gerrit_instances` | A Gerrit server of a CLA Group | `gerrit-instances` |
| `repositories` | A GitHub or GitLab repository | `repositories` |
| `users` | A contributor | `users` |
| `user_identities` | A contributor's GitHub or GitLab account | the account attributes of a `users` row |
| `user_emails` | A contributor's e-mail address | `user_emails` and `lf_email` of a `users` row |
| `signing_entities` | The name a company signs under, with its `b2b_org` and the sanctions gate | `companies` |
| `cclas` | A signed CCLA of one signing entity for one CLA Group | signed `ccla` rows of `signatures` |
| `ccla_managers` | A CLA Manager of a CCLA | `signature_acl` of a CCLA row |
| `ccla_manager_requests` | A request to become a CLA Manager | `cla-manager-requests` |
| `approval_list_entries` | One entry of a CCLA's approval list | the lists inside the CCLA row (who is approved) and `approvals` (dates, removed entries) |
| `signatures` | An ICLA, or an employee's acknowledgement under a CCLA | signed `cla` and `ecla` rows of `signatures` |
| `signing_requests` | An ICLA or CCLA that was started and is not signed yet | new; not filled by the import |
| `activity_events` | One entry of the activity log | `events` |

The three types of [02](./02-authorization-model.md) are `cla_groups` (`cla_group`), `cclas` (`ccla`) and `signatures` (`cla_signature`). Their ids are the object ids in OpenFGA.

`signing_entities` is not a company object. EasyCLA keeps no company profile and no company roles, as 02 says. It keeps three things that only EasyCLA has: the name a company signs under, an optional link to the platform's `b2b_org`, and the stored sanctions gate. One `b2b_org` can have several rows. Whether it stays a table depends on the answer to the signing entity question on 02 (open point 1).

## Designed from the queries

The PR check comes first. It decides whether every author of a pull request is covered.

| Question of the service | How the schema answers it |
|---|---|
| Which CLA Group covers this repository? | `repositories` by `provider` and `external_id` (`idx_repositories_external`) |
| Who is this commit author? | `user_identities` by `provider` and `external_id` or `login`, `user_emails` by `email` |
| Does the author have an ICLA for the group? | `signatures` by `cla_group_id` and `user_id`, only approved rows (`idx_signatures_group_user`) |
| Which CCLAs approve the author? | `approval_list_entries` by `criteria` and value, only active entries (`idx_approval_list_entries_value`), then `cclas` of the group |
| Has the author acknowledged under such a CCLA? | `signatures` with `ccla_id` (`idx_signatures_ccla`) |
| Is the company sanctioned? | `signing_entities.is_sanctioned` through the CCLA |
| The caller's own record (`/cla/me`) | `users` by `username` |
| The CCLAs of a company | `cclas` through `signing_entities.b2b_org_uid` |
| The activity of a CLA Group | `activity_events` by `cla_group_id`, newest first (`idx_activity_events_group`) |
| The activity of a CCLA | `activity_events` by `signing_entity_id` and `cla_group_id` together, never by the signing entity alone: its CCLAs in other CLA Groups are not the caller's (`idx_activity_events_entity`) |

Lists that go to the query service (01) are not served from these tables. The service publishes the rows.

## How a signature is tied to its signer

- A signature belongs to one `users` row (`signatures.user_id`), as today.
- The person is identified by `users.username`, the LF username, which is the `principal` the gateway passes on. It is also the `signer` in OpenFGA.
- A contributor who never signed in with the LF account has no username yet. Of the user rows with a signed and approved signature, 46% carry one today, and about 21% keep it after the import (03, open point 6). The row is found by the GitHub or GitLab account (`user_identities`) or by an e-mail address (`user_emails`) when the person proves that account on `/cla/me/identities` (01), and gets its username then.
- `proven_on` says when an account was proven by a login with GitHub or GitLab. It is empty for an imported account. Whether an imported account counts as proven is open point 3.
- The `signer_*` columns of a signature keep the identity as it was recorded at signing. They are a record, not a key.

## What today's data allows

A relational schema could demand more than DynamoDB did. These counts decide which rules the first migration sets.

| Rule a schema could set | Today's data | In `001` |
|---|---|---|
| One user row per LF username | 591 usernames are on more than one row (1,192 rows, up to 4) | Not unique yet. A plain index. See open point 4 |
| One user row per GitHub account | 788 accounts are on more than one row (1,605 rows, up to 14) | Not unique. A user can hold several accounts of one provider, each of them once |
| One user per e-mail address | 5,537 addresses are on more than one row | Not unique, and it should not be: an address is a way to find a row, not an identity |
| One row per repository of a provider | 69 repositories are in the table twice | Not unique. A plain index |
| One signed CCLA per signing entity and CLA Group | 12 of 3,217 pairs have more than one signed row; 10 pairs have two approved ones | Unique for approved rows (`uq_cclas_approved`); the import brings one row per pair (open point 6) |
| One approved ICLA per user and CLA Group | 259 pairs have more than one (530 rows, up to 5) | Not unique. They are the repeated envelopes that M5 stops ([lfx-self-serve#7296](https://github.com/linuxfoundation/lfx-self-serve/issues/7296)) |
| One approved acknowledgement per user, company and CLA Group | 392 triples have more than one (12,706 repeated rows for 393 pairs of person and CCLA) | Not unique in `001`; the import keeps one per person and CCLA: the contributor's own, otherwise the oldest |
| One active approval list entry per CCLA, kind and value | 1,453 entries are there more than once (2,974 rows) | Not unique. The import writes one per value of the CCLA row's list (open point 5) |
| An acknowledgement belongs to a CCLA | 87 approved acknowledgements are for a company with no signed CCLA in that CLA Group, 2 for a company whose CCLA is not approved | Required (`signatures_ccla_check`). The 87 rows are reported, not imported |
| An approval list entry belongs to a CCLA | 82 entries point at a row that is not a signed CCLA, 4 of them at no CCLA row at all | Required. The 82 rows are reported |
| An acknowledgement is in the CLA Group of its CCLA | not checkable in DynamoDB | Required: the foreign key holds both columns |

## Field mapping

Of the 246 attributes observed in the twelve tables during the inventory, the importer maps 173 and omits 73. It also handles the optional GitLab group list defined by the legacy service. For every table the first list says where an attribute goes, the second why one is left out. Rules that hold everywhere: a time goes through the one parser of 03 and becomes UTC; a string is trimmed; an empty string, a NULL and the words `None` and `null` are no value; a Salesforce project id is looked up for its v2 project uid, and a row that cannot be mapped is reported.

### `signatures`

105,917 rows, 55 attributes: 39 imported, 16 not.

| Attribute | Target | Rule |
|---|---|---|
| `signature_id` | `cclas`: `id`, `signed_document_key`; `signatures`: `id`, `signed_document_key` | keep the ID. For signed ICLAs and CCLAs, the expected PDF key is `contract-group/<CLA Group id>/icla/<user id>/<signature id>.pdf` or `.../ccla/<company id>/<signature id>.pdf`, using the original user ID before merging (open point 4). Leave `signed_document_key` null for acknowledgements |
| `signature_type` | `signatures`: `kind` | `ccla` rows go to `cclas`; `cla` without a company is `icla`; `cla` with a company and `ecla` are `acknowledgement` |
| `signature_reference_id` | `cclas`: `signing_entity_id`; `signatures`: `user_id` | the company id of a CCLA row, the user id of the other rows |
| `signature_project_id` | `cclas`: `cla_group_id`; `signatures`: `cla_group_id` | a row whose CLA Group does not exist is reported |
| `signature_user_ccla_company_id` | `signatures`: `ccla_id` | resolved to the current CCLA of that signing entity for the CLA Group: the signed and approved one; of a pair signed twice the row that carries the approval list, else the row signed later (open point 6); no signed CCLA: reported |
| `signature_approved` | `cclas`: `approved`; `signatures`: `approved` | a row without the attribute is not approved, as today, and is reported (4 signed rows) |
| `signature_document_major_version` | `cclas`: `document_major_version`; `signatures`: `document_major_version` |  |
| `signature_document_minor_version` | `cclas`: `document_minor_version`; `signatures`: `document_minor_version` |  |
| `signature_envelope_id` | `cclas`: `docusign_envelope_id`; `signatures`: `docusign_envelope_id` | Prefer the `EnvelopeID` in the stored XML. In the initial inventory the IDs differed on 3,367 signed rows with completed XML. Some manual agreements share an envelope. Review unresolved cases by signature ID without changing approval. |
| `signature_embargo_acked` | `cclas`: `embargo_acked`; `signatures`: `embargo_acked` |  |
| `signature_return_url_type` | `signatures`: `signed_via` | in lower case: `github`, `gitlab`, `gerrit`; today's rule: a `github:` or `gitlab:` entry of `signature_acl` decides first, this attribute second (61,479 of the 99,455 signed ICLAs and acknowledgements have no value here) |
| `signed_on` | `cclas`: `signed_on`; `signatures`: `signed_on` | first that exists: `signed_on`, `user_docusign_date_signed`, `date_created` |
| `user_docusign_date_signed` | `cclas`: `signed_on`; `signatures`: `signed_on` | see `signed_on`; a time without a zone is US Pacific time, 7 or 8 hours behind `signed_on`; 35 signed rows have no other date |
| `date_created` | `cclas`: `created_on`; `signatures`: `created_on` |  |
| `approx_date_created` | `cclas`: `created_on`, `created_on_is_approximate`; `signatures`: `created_on`, `created_on_is_approximate` | used when `date_created` is missing, with the flag set |
| `date_modified` | `cclas`: `updated_on`; `signatures`: `updated_on` |  |
| `signature_acl` | `ccla_managers`: `username`, `cclas`: `first_manager_requires_support`, `signatures`: `signed_via`, `signer_github_id` | CCLAs keep one manager per confirmed LF account. The import reports unconfirmed names. In the original inventory, 460 of 4,344 entries on approved CCLAs had no LF account. That left 291 CCLAs with only unconfirmed names and 145 with an empty list. Other rows: a `github:` or `gitlab:` entry gives `signed_via`, and the number in `github:<id>` gives `signer_github_id` when `user_github_id` is missing |
| `signatory_name` | `cclas`: `signatory_name` | the signatory named when the CCLA was requested |
| `signing_entity_name` | `cclas`: `signing_entity_name` | the name as it was signed; present on 1,142 of the 3,229 signed CCLAs, then `signature_reference_name`, then the signing entity's name |
| `auto_create_ecla` | `cclas`: `auto_create_ecla` |  |
| `user_lf_username` | `signatures`: `signer_username` | never filled on a CCLA row |
| `user_docusign_name` | `cclas`: `signer_docusign_name`; `signatures`: `signer_docusign_name` | the name DocuSign recorded for the signer; the ICLA list shows it next to `user_name`, they differ on about 5,300 signed ICLAs. `cclas`: filled on 993 signed rows, on 46 of them it is not the `signatory_name` |
| `user_name` | `signatures`: `signer_name` | the name on the user row at signing time; never filled on a CCLA row |
| `user_email` | `signatures`: `signer_email` | in lower case; never filled on a CCLA row |
| `user_github_id` | `signatures`: `signer_github_id` | otherwise the number in the `github:<id>` entry of `signature_acl`: 42,217 signed rows have it only there |
| `user_github_username` | `signatures`: `signer_github_username` | a value that is a UUID is reported and left out |
| `user_gitlab_username` | `signatures`: `signer_gitlab_username` |  |
| `date_invalidated` | `cclas`: `invalidated_on`; `signatures`: `invalidated_on` |  |
| `invalidated_by` | `cclas`: `invalidated_by`; `signatures`: `invalidated_by` |  |
| `invalidation_reason` | `cclas`: `invalidation_reason`; `signatures`: `invalidation_reason` |  |
| `invalidation_note` | `cclas`: `invalidation_note`; `signatures`: `invalidation_note` |  |
| `note` | `cclas`: `note`; `signatures`: `note` |  |
| `Note` | `cclas`: `note`; `signatures`: `note` | merged into `note` |
| `email_whitelist` | `approval_list_entries`: `criteria`, `value`, `active` | the lists inside the CCLA row are the source of who is approved today (both backends decide from them): one active `email` entry per value; its dates come from the matching `approvals` row, an entry without one gets a `uuid5` id |
| `domain_whitelist` | `approval_list_entries`: `criteria`, `value`, `active` | as `email_whitelist`, criteria `email_domain` |
| `github_whitelist` | `approval_list_entries`: `criteria`, `value`, `active` | as `email_whitelist`, criteria `github_username` |
| `github_org_whitelist` | `approval_list_entries`: `criteria`, `value`, `active` | as `email_whitelist`, criteria `github_org` |
| `gitlab_username_approval_list` | `approval_list_entries`: `criteria`, `value`, `active` | as `email_whitelist`, criteria `gitlab_username` |
| `signature_reference_name` | `cclas`: `signing_entity_name` | second choice for the signing entity name of a CCLA: the company name copied when the CCLA was requested |

The legacy service also writes `gitlab_org_approval_list`. The inventory found no values for it. Each value follows the same rules as `email_whitelist`, with `gitlab_org` as the criterion in `approval_list_entries`.

[Migration 004](../../backend/db/migrations/004_first_manager_support.up.sql) adds `cclas.first_manager_requires_support`. The import sets it for a nonempty list with no confirmed LF account. An empty list or any confirmed manager leaves it false. The first-manager route returns 409 if the flag is true or a manager exists. Support clears the flag when it assigns a verified manager. The check survives cleanup of import warnings.

Not imported:

| Attribute | Why |
|---|---|
| `signature_reference_type` | Decides the target table: `company` to `cclas`, `user` to `signatures` |
| `signature_signed` | Import only signed rows. Report unsigned rows with a completed DocuSign envelope separately. A recipient can finish while the envelope is still sent. |
| `user_docusign_raw_xml` | DocuSign's raw answer with personal data; DynamoDB stays as the archive (03, open point 4); read the envelope ID for signed rows and the envelope status for unsigned rows |
| `signature_sign_url` | Link of the signing step, used once |
| `signature_callback_url` | As `signature_sign_url` |
| `signature_return_url` | As `signature_sign_url` |
| `signature_reference_name_lower` | Index attribute, exists only for DynamoDB queries |
| `sigtype_signed_approved_id` | Index attribute, exists only for DynamoDB queries |
| `sig_type_signed_approved_id` | Index attribute, exists only for DynamoDB queries |
| `company_id` | Copy on `ecla` rows; the CCLA decides |
| `company_name` | Copied name; the id decides |
| `company_sfid` | Copy on `ecla` rows; the CCLA decides |
| `project_id` | Copy of `signature_project_id` on `ecla` rows |
| `project_name` | Copied name; the id decides |
| `project_sfid` | Copy on `ecla` rows; the CLA Group decides |
| `version` | `v1` / `v2` marker of the old API generations |

### `users`

248,644 rows, 18 attributes: 12 imported, 6 not.

| Attribute | Target | Rule |
|---|---|---|
| `user_id` | `users`: `id` | kept as it is |
| `lf_username` | `users`: `username` | trimmed; the words `None` and `null` are no value; requires an LF account with a matching verified email or GitHub login. A login match requires a positive source ID and produces a warning if no email matched. The auth service supplies the login only. The importer never searches by email. A dropped value is listed (19,284 of the 36,826 signer rows with a value are no LF account, so about 21% of the signers keep a username) |
| `user_name` | `users`: `name` |  |
| `note` | `users`: `note` |  |
| `date_created` | `users`: `created_on` |  |
| `date_modified` | `users`: `updated_on` |  |
| `user_github_id` | `user_identities`: `external_id` | one row with `provider` = `github` |
| `user_github_username` | `user_identities`: `login` | a value that is a UUID or a URL is reported and left out |
| `user_gitlab_id` | `user_identities`: `external_id` | one row with `provider` = `gitlab` |
| `user_gitlab_username` | `user_identities`: `login` |  |
| `user_emails` | `user_emails`: `email` | one row per address, in lower case |
| `lf_email` | `user_emails`: `email`, `is_lf_email` | its row gets `is_lf_email` = true |

Not imported:

| Attribute | Why |
|---|---|
| `lf_sub` | On 19 rows; the auth service resolves a username |
| `admin` | Flag of the old consoles; roles are the platform's |
| `user_external_id` | Salesforce Contact or Lead id, a v1 id |
| `user_company_id` | The company a contributor picked last; an acknowledgement carries its company. The new check counts an acknowledgement under any approved CCLA of the CLA Group that still approves the contributor - a deliberate difference (at most 231 of 18,346 contributor and CLA Group pairs, all towards covered), with the product owner |
| `company_id` | As `user_company_id`, on 143 rows |
| `version` | `v1` / `v2` marker of the old API generations |

### `companies`

3,821 rows, 14 attributes: 10 imported, 4 not.

| Attribute | Target | Rule |
|---|---|---|
| `company_id` | `signing_entities`: `id` | kept as it is |
| `company_name` | `signing_entities`: `name` | trimmed |
| `signing_entity_name` | `signing_entities`: `signing_entity_name` | trimmed |
| `company_external_id` | `signing_entities`: `b2b_org_uid`, `legacy_external_id` | keep the original in `legacy_external_id`. Set `b2b_org_uid` only when member-service returns the matching Account. Otherwise report the unlinked company and keep its CCLAs and signatures |
| `is_sanctioned` | `signing_entities`: `is_sanctioned` |  |
| `sanction_origin` | `signing_entities`: `sanction_origin` |  |
| `sanctioned_date` | `signing_entities`: `sanctioned_on` |  |
| `note` | `signing_entities`: `note` |  |
| `date_created` | `signing_entities`: `created_on` |  |
| `date_modified` | `signing_entities`: `updated_on` |  |

Not imported:

| Attribute | Why |
|---|---|
| `company_acl` | Access list of the old consoles; company roles are on `b2b_org`, CLA Managers on the CCLA |
| `company_manager_id` | The user who created the row |
| `previous_company_external_id` | Trace of the organization import; the activity log has it |
| `version` | `v1` / `v2` marker of the old API generations |

### `projects`

83 rows, 20 attributes: 14 imported, 6 not.

| Attribute | Target | Rule |
|---|---|---|
| `project_id` | `cla_groups`: `id` | kept as it is |
| `project_name` | `cla_groups`: `name` | trimmed |
| `project_description` | `cla_groups`: `description` |  |
| `foundation_sfid` | `cla_groups`: `legacy_foundation_sfid`, `foundation_project_uid` | Look up the selected foundation in v2. Keep an explicit group foundation and report conflicting project links. |
| `project_external_id` | `cla_groups`: `legacy_foundation_sfid` | Only when neither the group nor its linked projects give a foundation. |
| `project_icla_enabled` | `cla_groups`: `icla_enabled` |  |
| `project_ccla_enabled` | `cla_groups`: `ccla_enabled` |  |
| `project_ccla_requires_icla_signature` | `cla_groups`: `ccla_requires_icla` |  |
| `project_template_id` | `cla_groups`: `template_id` |  |
| `note` | `cla_groups`: `note` |  |
| `date_created` | `cla_groups`: `created_on` |  |
| `date_modified` | `cla_groups`: `updated_on` |  |
| `project_individual_documents` | `cla_group_documents`: `cla_type` | one row per list entry with `cla_type` = `icla`; the entry's fields are mapped below |
| `project_corporate_documents` | `cla_group_documents`: `cla_type` | one row per list entry with `cla_type` = `ccla` |

Fields of one entry of `project_individual_documents` or `project_corporate_documents`:

| Field | Target | Rule |
|---|---|---|
| `document_major_version` | `cla_group_documents`: `major_version` |  |
| `document_minor_version` | `cla_group_documents`: `minor_version` |  |
| `document_name` | `cla_group_documents`: `name` |  |
| `document_content_type` | `cla_group_documents`: `content_type` |  |
| `(the entry has no id)` | `cla_group_documents`: `id` | a `uuid5` of the CLA Group, the type, the version and `document_creation_date`: the 194 production documents get 194 ids (164 without the date) |
| `document_file_id` | `cla_group_documents`: `file_id` |  |
| `document_s3_url` | `cla_group_documents`: `storage_key` | keep the decoded object key from the legacy bucket for this stage. Only when the URL is absent and the content type starts with `storage+`, use the file ID as the key. Report invalid, missing and cross-stage references and leave the key empty |
| `document_author_name` | `cla_group_documents`: `author_name` |  |
| `document_legal_entity_name` | `cla_group_documents`: `legal_entity_name` |  |
| `document_preamble` | `cla_group_documents`: `preamble` |  |
| `document_tabs` | `cla_group_documents`: `tabs` | the list of DocuSign tabs as JSON |
| `document_creation_date` | `cla_group_documents`: `created_on` |  |

Not imported:

| Attribute | Why |
|---|---|
| `project_live` | Only the metrics job read it, and that job is not rebuilt (04 #8) |
| `project_member_documents` | A document type that is not offered; one row has an entry |
| `project_acl` | Access list of the old consoles; project roles are the platform's |
| `project_name_lower` | Index attribute, exists only for DynamoDB queries |
| `root_project_repositories_count` | A count; it is computed |
| `version` | `v1` / `v2` marker of the old API generations |

### `projects-cla-groups`

90 rows, 12 attributes: 6 imported, 6 not.

| Attribute | Target | Rule |
|---|---|---|
| `project_sfid` | `cla_group_projects`: `legacy_project_sfid`, `project_uid`, `id` | the v2 project uid is looked up; `id` is a `uuid5` of the legacy id |
| `cla_group_id` | `cla_group_projects`: `cla_group_id` | a row without one is reported |
| `foundation_sfid` | `cla_group_projects`: `is_foundation`, `cla_groups`: `legacy_foundation_sfid`, `foundation_project_uid` | Set the flag when the SFID equals `project_sfid`. A single distinct linked foundation fills a missing group foundation. If links disagree, report the conflict and leave the missing foundation unset. |
| `note` | `cla_group_projects`: `note` |  |
| `date_created` | `cla_group_projects`: `created_on` |  |
| `date_modified` | `cla_group_projects`: `updated_on` |  |

Not imported:

| Attribute | Why |
|---|---|
| `cla_group_name` | Copied name; the id decides |
| `foundation_name` | Copied name; the id decides |
| `project_name` | Copied name; the id decides |
| `project_external_id` | Never filled |
| `repositories_count` | A count; it is computed |
| `version` | `v1` / `v2` marker of the old API generations |

### `repositories`

4,044 rows, 17 attributes: 16 imported, 1 not.

| Attribute | Target | Rule |
|---|---|---|
| `repository_id` | `repositories`: `id` | kept as it is |
| `repository_type` | `repositories`: `provider` |  |
| `repository_external_id` | `repositories`: `external_id` | the provider's repository id |
| `repository_organization_name` | `repositories`: `organization_name` |  |
| `repository_name` | `repositories`: `name` |  |
| `repository_full_path` | `repositories`: `full_path` |  |
| `repository_url` | `repositories`: `url` |  |
| `repository_project_id` | `repositories`: `cla_group_id` |  |
| `project_sfid` | `repositories`: `legacy_project_sfid`, `project_uid` | the owning project; the v2 project uid is looked up |
| `repository_sfdc_id` | `repositories`: `legacy_project_sfid` | the parent foundation in rows written by the `/v4` API; used only when `project_sfid` is missing, as today's code does |
| `enabled` | `repositories`: `enabled` |  |
| `is_remote_deleted` | `repositories`: `is_remote_deleted` | missing means false |
| `was_cla_enforced` | `repositories`: `was_cla_enforced` | missing means false |
| `note` | `repositories`: `note` |  |
| `date_created` | `repositories`: `created_on` |  |
| `date_modified` | `repositories`: `updated_on` |  |

Not imported:

| Attribute | Why |
|---|---|
| `version` | `v1` / `v2` marker of the old API generations |

### `github-orgs`

119 rows, 15 attributes: 13 imported, 2 not.

| Attribute | Target | Rule |
|---|---|---|
| `organization_name` | `github_organizations`: `name`, `id` | `id` is a `uuid5` of the name in lower case; two pairs of rows differ only by case: the enabled row with the installation is imported, the other one is listed |
| `organization_installation_id` | `github_organizations`: `installation_id` |  |
| `project_sfid` | `github_organizations`: `legacy_project_sfid`, `project_uid` | the project the organization was connected under; the v2 project uid is looked up. An organization carries no CLA Group: each repository has its own (4 organizations have enabled repositories in several CLA Groups, one in 13) |
| `enabled` | `github_organizations`: `enabled` |  |
| `auto_enabled` | `github_organizations`: `auto_enabled` |  |
| `auto_enabled_cla_group_id` | `github_organizations`: `auto_enabled_cla_group_id` | an empty string is no value |
| `branch_protection_enabled` | `github_organizations`: `branch_protection_enabled` |  |
| `skip_cla` | `github_organizations`: `skip_cla` | the map as JSON |
| `enable_co_authors` | `github_organizations`: `enable_co_authors` | the map as JSON |
| `note` | `github_organizations`: `note` | trimmed |
| `date_created` | `github_organizations`: `created_on` |  |
| `date_modified` | `github_organizations`: `updated_on` |  |
| `organization_sfid` | `github_organizations`: `legacy_foundation_sfid`, `foundation_project_uid` | the foundation the organization is listed under; differs from `project_sfid` on 50 of the 117 rows; the v2 project uid is looked up |

Not imported:

| Attribute | Why |
|---|---|
| `organization_name_lower` | Index attribute, exists only for DynamoDB queries |
| `version` | `v1` / `v2` marker of the old API generations |

### `gitlab-orgs`

5 rows, 19 attributes: 14 imported, 5 not.

| Attribute | Target | Rule |
|---|---|---|
| `organization_id` | `gitlab_groups`: `id` | kept as it is |
| `external_gitlab_group_id` | `gitlab_groups`: `external_group_id` |  |
| `organization_name` | `gitlab_groups`: `name` |  |
| `organization_full_path` | `gitlab_groups`: `full_path` |  |
| `organization_url` | `gitlab_groups`: `url` |  |
| `project_sfid` | `gitlab_groups`: `legacy_project_sfid`, `project_uid` | as for GitHub organizations |
| `enabled` | `gitlab_groups`: `enabled` |  |
| `auto_enabled` | `gitlab_groups`: `auto_enabled` |  |
| `auto_enabled_cla_group_id` | `gitlab_groups`: `auto_enabled_cla_group_id` |  |
| `branch_protection_enabled` | `gitlab_groups`: `branch_protection_enabled` |  |
| `note` | `gitlab_groups`: `note` |  |
| `date_created` | `gitlab_groups`: `created_on` |  |
| `date_modified` | `gitlab_groups`: `updated_on` |  |
| `organization_sfid` | `gitlab_groups`: `legacy_foundation_sfid`, `foundation_project_uid` | the foundation the group is listed under; differs from `project_sfid` on all 5 rows; the v2 project uid is looked up |

Not imported:

| Attribute | Why |
|---|---|
| `auth_info` | The group's OAuth token: a secret, not a plain column (open point 2) |
| `auth_expiry_time` | Belongs to the token |
| `auth_state` | One-time value of the OAuth step |
| `organization_name_lower` | Index attribute, exists only for DynamoDB queries |
| `version` | `v1` / `v2` marker of the old API generations |

### `gerrit-instances`

6 rows, 12 attributes: 7 imported, 5 not.

| Attribute | Target | Rule |
|---|---|---|
| `gerrit_id` | `gerrit_instances`: `id` | kept as it is |
| `project_id` | `gerrit_instances`: `cla_group_id` |  |
| `gerrit_name` | `gerrit_instances`: `name` |  |
| `gerrit_url` | `gerrit_instances`: `url` |  |
| `project_sfid` | `gerrit_instances`: `legacy_project_sfid`, `project_uid` | the v2 project uid is looked up |
| `date_created` | `gerrit_instances`: `created_on` |  |
| `date_modified` | `gerrit_instances`: `updated_on` |  |

Not imported:

| Attribute | Why |
|---|---|
| `group_id_icla` | Only the LDAP group updates read the Gerrit group ids and names, and they are not rebuilt (04 #8) |
| `group_name_icla` | As `group_id_icla` |
| `group_id_ccla` | As `group_id_icla` |
| `group_name_ccla` | As `group_id_icla` |
| `version` | `v1` / `v2` marker of the old API generations |

### `approvals`

14,797 rows, 13 attributes: 10 imported, 3 not.

| Attribute | Target | Rule |
|---|---|---|
| `approval_id` | `approval_list_entries`: `id` | kept as it is |
| `signature_id` | `approval_list_entries`: `ccla_id` | an entry whose CCLA is not imported is reported; of a CCLA signed twice, the row that carries the list is the current one (open point 6) |
| `approval_criteria` | `approval_list_entries`: `criteria` | `email`, `domain` to `email_domain`, `githubUsername` to `github_username`, `githubOrg` to `github_org`, `gitlabUsername` to `gitlab_username`, `gitlabOrg` to `gitlab_org` |
| `approval_name` | `approval_list_entries`: `value` | trimmed |
| `active` | `approval_list_entries`: `active` | an entry is active only when the CCLA row's list carries its value; an `approvals` row that is active but not in the list is imported as removed and reported (3,973 list entries are not active in `approvals`, on about 1,200 of the 3,218 approved CCLAs) |
| `date_added` | `approval_list_entries`: `added_on` |  |
| `date_removed` | `approval_list_entries`: `removed_on` |  |
| `note` | `approval_list_entries`: `note` |  |
| `date_created` | `approval_list_entries`: `created_on` | Go's time form on 72% of the rows |
| `date_modified` | `approval_list_entries`: `updated_on` |  |

Not imported:

| Attribute | Why |
|---|---|
| `company_id` | Follows from the CCLA |
| `project_id` | Follows from the CCLA |
| `approval_company_name` | Copied name; the id decides |

### `cla-manager-requests`

120 rows, 15 attributes: 9 imported, 6 not.

| Attribute | Target | Rule |
|---|---|---|
| `request_id` | `ccla_manager_requests`: `id` | kept as it is |
| `project_id` | `ccla_manager_requests`: `cla_group_id` |  |
| `company_id` | `ccla_manager_requests`: `signing_entity_id`, `ccla_id` | `ccla_id` is set when the signing entity has a signed CCLA for the CLA Group |
| `user_id` | `ccla_manager_requests`: `requester_username` | an LF username by its shape; the import checks it |
| `user_name` | `ccla_manager_requests`: `requester_name` |  |
| `user_email` | `ccla_manager_requests`: `requester_email` | in lower case |
| `status` | `ccla_manager_requests`: `status` |  |
| `date_created` | `ccla_manager_requests`: `created_on` |  |
| `date_modified` | `ccla_manager_requests`: `updated_on` |  |

Not imported:

| Attribute | Why |
|---|---|
| `company_name` | Copied name; the id decides |
| `project_name` | Copied name; the id decides |
| `company_external_id` | Follows from the signing entity |
| `project_external_id` | Follows from the CLA Group |
| `user_external_id` | A v1 id, on 7 rows |
| `version` | `v1` / `v2` marker of the old API generations |

### `events`

153,759 rows, 36 attributes: 23 imported, 13 not.

| Attribute | Target | Rule |
|---|---|---|
| `event_id` | `activity_events`: `id` | kept as it is |
| `event_type` | `activity_events`: `event_type` | a row without one is reported |
| `event_time` | `activity_events`: `occurred_on` |  |
| `event_user_id` | `activity_events`: `actor_user_id` | when it is a UUID; other values go to `legacy` |
| `event_lf_username` | `activity_events`: `actor_username` |  |
| `event_user_name` | `activity_events`: `actor_name` |  |
| `event_cla_group_id` | `activity_events`: `cla_group_id` |  |
| `event_cla_group_name` | `activity_events`: `cla_group_name` | the name as it was |
| `event_project_id` | `activity_events`: `cla_group_id`, `legacy` | a UUID is the CLA Group when `event_cla_group_id` is missing; a Salesforce id goes to `legacy` |
| `event_project_sfid` | `activity_events`: `project_uid`, `legacy` | the v2 project uid is looked up; the legacy id is kept in `legacy` |
| `event_project_name` | `activity_events`: `project_name` | the name as it was |
| `event_sf_project_name` | `activity_events`: `project_name` | when `event_project_name` is missing |
| `event_company_id` | `activity_events`: `signing_entity_id` | when it is a UUID |
| `event_company_name` | `activity_events`: `company_name` | the name as it was |
| `event_company_sfid` | `activity_events`: `legacy` |  |
| `event_parent_project_sfid` | `activity_events`: `legacy` |  |
| `event_parent_project_name` | `activity_events`: `legacy` |  |
| `foundation_sfid` | `activity_events`: `legacy` |  |
| `event_summary` | `activity_events`: `summary` |  |
| `event_data` | `activity_events`: `data` |  |
| `contains_pii` | `activity_events`: `contains_pii` | missing means false |
| `date_created` | `activity_events`: `created_on` | `DD-MM-YYYY` on 69% of the rows; `event_time` is used when it has no time |
| `date_modified` | `activity_events`: `updated_on` | as `date_created` |

Not imported:

| Attribute | Why |
|---|---|
| `event_date` | The day of `event_time` |
| `event_time_epoch` | `event_time` as a number |
| `event_date_and_contains_pii` | Index attribute, exists only for DynamoDB queries |
| `company_id_external_project_id` | Index attribute, exists only for DynamoDB queries |
| `company_sfid_cla_group_id` | Index attribute, exists only for DynamoDB queries |
| `company_sfid_foundation_sfid` | Index attribute, exists only for DynamoDB queries |
| `company_sfid_project_id` | Index attribute, exists only for DynamoDB queries |
| `event_cla_group_name_lower` | Index attribute, exists only for DynamoDB queries |
| `event_company_name_lower` | Index attribute, exists only for DynamoDB queries |
| `event_data_lower` | Index attribute, exists only for DynamoDB queries |
| `event_project_name_lower` | Index attribute, exists only for DynamoDB queries |
| `event_user_name_lower` | Index attribute, exists only for DynamoDB queries |
| `version` | `v1` / `v2` marker of the old API generations |

## Column types

| Type | Used for | Why |
|---|---|---|
| `UUID` | Primary keys and references | Today's ids are UUIDs and are kept. Links, PDFs and DocuSign envelopes refer to them |
| `TEXT` | Names, notes, URLs, usernames, `b2b_org_uid` | No length is enforced today. The `b2b_org` uid is the 18-character Account id that member-service returns |
| `VARCHAR(20)` with `CHECK` | `kind`, `cla_type`, `provider`, `criteria`, `status`, `signed_via` | A fixed set of values, as in both rewrites |
| `BIGINT` | Ids of GitHub and GitLab: account, repository, group, installation | They are numbers and can pass 2^31 |
| `INTEGER` | Document versions | Small numbers |
| `BOOLEAN` | Switches and flags | They are booleans today, except where an attribute is missing, which means false |
| `TIMESTAMPTZ` | Every time | Six source formats become one |
| `JSONB` | `tabs` of a document, `skip_cla` and `enable_co_authors` of a GitHub organization, `legacy` of an activity entry | Stored and returned as a whole, never searched by key |

## Not in this migration

| What | Where it comes |
|---|---|
| The outbox tables for OpenFGA and the search index, and the record of deletions | With the service skeleton ([lfx-self-serve#7641](https://github.com/linuxfoundation/lfx-self-serve/issues/7641)), taken over from Mentorship's `fga_outbox`, `index_outbox` and `object_deletions` |
| A place for incoming GitHub events ("store the event, answer, then work", 01) | With the webhook routes |
| Progress and quarantine tables of the import | With the import ([lfx-self-serve#7657](https://github.com/linuxfoundation/lfx-self-serve/issues/7657)): it commits in batches and records its progress per table, so a stopped run continues |
| The OAuth token of a GitLab group | Open point 2 |
| The notification switches of a CLA Group (01) | With the CLA Maintainer story, when their list is known |

## Open points

| # | Point | Proposal | Decision |
|---|---|---|---|
| 1 | `signing_entities` as a table | Keep it: it carries the signing entity name, the `b2b_org` link and the sanctions gate, and it keeps today's company ids that signatures, approval lists and PDFs refer to. The other way is to put the three on `cclas` | Agreed 2026-12-29 |
| 2 | Where the OAuth token of a GitLab group is stored | Not in a plain column. Encrypted with a key the platform manages, or one secret per group in the platform's secret store | Decided 2026-12-29: an encrypted column, the key in the secret store, as the architecture draft says |
| 3 | Is an imported GitHub or GitLab account proven? | No: `proven_on` stays empty, and a signature binds the account only after a login with it, as plan M5 says | Decided 2026-12-29: they stay unproven; the pull request check still matches them, as today; proof is needed only before an LF username is attached to an imported record (81% of the signers are matched by a GitHub account) |
| 4 | 591 LF usernames are on more than one user row | The import merges them into the oldest row, repoints their signatures and keeps every GitHub and GitLab account of the merged rows (4 of the usernames have two GitHub accounts). A later migration makes the username unique, as Mentorship did for `lfid` | Decided 2026-12-29: merge; the PDF key is stored first, because the merge gives 14 signed ICLAs another user id |
| 5 | 1,453 approval list entries are there more than once | The import keeps the oldest active row of each and reports the others | Decided 2026-12-29: whether the kept entry is active follows from 03 #1 (the CCLA row's list decides) |
| 6 | 10 pairs of signing entity and CLA Group have two approved CCLAs | Only the current CCLA of the pair is imported: the row that carries the approval list, when neither has one the row signed later (all 10 pairs are one CCLA signed twice within minutes by the same person, none newer than 2022, 4 in use). Its acknowledgements and the active approval list entries go to it; the other row goes on the report with the id of the current one. One approved CCLA per signing entity and CLA Group is a unique key | Decided 2026-12-29 |
| 7 | The unsigned requests of today (03, open point 3) | Not imported. `signing_requests` starts empty | Decided 2026-12-29: `signing_requests` starts empty, open envelopes are not carried over ([lfx-self-serve#7673](https://github.com/linuxfoundation/lfx-self-serve/issues/7673)) |
| 8 | `project_live`, `was_cla_enforced`, `is_remote_deleted`, the Gerrit group ids | `is_remote_deleted` and `was_cla_enforced` are imported: automatic enabling reads them. `project_live` and the Gerrit group ids and names are not: only the metrics job and the LDAP group updates read them, and neither is rebuilt | Decided 2026-12-29 |
| 9 | `ccla_manager_requests.requester_username` | The source value is an LF username by its shape. The import verifies it against the auth service and reports the rest | Agreed 2026-12-29 |
