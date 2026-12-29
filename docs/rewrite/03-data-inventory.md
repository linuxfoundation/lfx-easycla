<!-- Copyright The Linux Foundation and each contributor to LFX. -->
<!-- SPDX-License-Identifier: MIT -->

# EasyCLA rewrite — 03: Data inventory

Status: first draft, for the EasyCLA team. The Postgres schema and the import are designed from it.
Related: [01-route-list.md](./01-route-list.md), [02-authorization-model.md](./02-authorization-model.md)

Today's EasyCLA data as it is in production: every DynamoDB table with its row count, the attributes that are really filled, and the quirks an import has to handle. It is the first step of the schema task ([lfx-self-serve#7656](https://github.com/linuxfoundation/lfx-self-serve/issues/7656)). It decides nothing: the proposals are marked as proposals.

## How it was measured

- **Measured.** A read-only scan of all `cla-prod-*` tables on 2026-12-23. It kept statistics only: how often an attribute is present, its DynamoDB types and the shape of its values. No row left the scan.
- **Read from the code.** "Named in code" says whether the attribute name appears as a string in today's backends, outside tests and generated code: `cla-backend-go` (the `/v3` and `/v4` API) and `cla-backend-legacy` (`/v1` and `/v2`). It is a text search, so a name can be listed although nothing reads it any more.
- Counts move every day. The attribute statistics and the cross-table counts ("What a signature row is", "Who the signer is", "Rows that point nowhere") come from two scans a few minutes apart, and one ICLA was signed in between: the first scan has 102,262 signed rows, the second 102,263. The import and its verification count again.

## What we take over from the two rewrites

Crowdfunding ([data design](https://github.com/linuxfoundation/lfx-crowdfunding/blob/main/backend/docs/rewrite/data-design_and_migration.md), [migration plan](https://github.com/linuxfoundation/lfx-crowdfunding/blob/main/backend/docs/rewrite/05-migration-plan.md)) and Mentorship ([migration plan](https://github.com/linuxfoundation/lfx-mentorship/blob/main/docs/rewrite/03-migration-plan.md)) moved from DynamoDB to Postgres the same way. EasyCLA follows them.

| Their practice | Here |
|---|---|
| An inventory of the source tables first. Then a source-to-target table map and a field mapping that also lists every dropped field | This document is the inventory. The two maps come with the schema |
| UUID primary keys. An id that is already a UUID is kept. A row without an id of its own gets a deterministic `uuid5` from its natural key | The key of every imported table is a UUID, except `projects-cla-groups` and `github-orgs`. Entries of lists inside a row need the `uuid5` |
| `TIMESTAMPTZ` for every time, and one parser for all source formats | Six formats, see Quirks |
| The import only reads DynamoDB. It writes with `ON CONFLICT ... DO UPDATE` in dependency order, so it can run again at any time | The same. EasyCLA is larger, so the import also commits in batches and records its progress per table: a run that stopped continues where it was |
| A row that cannot be mapped is reported or quarantined. It is never imported silently, and it never stops the run | The same. The rows under "Rows that point nowhere" are the first candidates |
| A verify script compares counts and content after every run | The same, and every signature row by row (plan M5) |
| Numbered SQL migrations. An applied migration is never edited | The same |

The size is different. Crowdfunding imported about 42,000 rows, and Mentorship describes its data as "thousands to low tens of thousands of rows". The EasyCLA tables proposed for import hold about 531,000 rows, and its signatures are legal records.

## Tables

"Proposal" is a first reading for the schema, not a decision.

| Table | Rows | Key | What it holds | Proposal |
|---|---:|---|---|---|
| `signatures` | 105,917 | `signature_id` | ICLAs, CCLAs and employee acknowledgements. A CCLA row also holds its CLA Managers and an old copy of its approval list | Import |
| `users` | 248,644 | `user_id` | A contributor or a signed-in user: LF username, GitHub and GitLab account, e-mail addresses | Import the rows that something refers to (open point 5) |
| `companies` | 3,821 | `company_id` | A company as a signing entity, with its Salesforce Account id | Import as the link from a CCLA to its `b2b_org` and its signing entity name. EasyCLA keeps no company object of its own (02) |
| `projects` | 83 | `project_id` | A CLA Group with the versions of its documents | Import |
| `projects-cla-groups` | 90 | `project_sfid` | Which project belongs to which CLA Group | Import, with the v2 project uid |
| `repositories` | 4,044 | `repository_id` | GitHub and GitLab repositories | Import |
| `github-orgs` | 119 | `organization_name` | Connected GitHub organizations | Import |
| `gitlab-orgs` | 5 | `organization_id` | Connected GitLab groups, each with its OAuth token | Import. The token is a secret (see Quirks) |
| `gerrit-instances` | 6 | `gerrit_id` | Gerrit servers of a CLA Group | Import |
| `approvals` | 14,797 | `approval_id` | One row per approval list entry, removed entries included | Import |
| `cla-manager-requests` | 120 | `request_id` | Requests to become a CLA Manager | Import. The route list keeps these requests |
| `events` | 153,759 | `event_id` | The activity log | Import |
| `ccla-whitelist-requests` | 252 | `request_id` | A contributor's request to be put on an approval list. The last one was created in 2022-05 | Not imported: no route is rebuilt for it. To confirm (open point 9) |
| `company-invites` | 452 | `company_invite_id` | Requests to join a company in today's consoles | Not imported: not rebuilt (01). To confirm |
| `user-permissions` | 45 | `username` | Project rights of the v1 console, last changed in 2021-09 | Not imported: project rights come from the platform. To confirm |
| `store` | about 4,700 | `key` | Short-lived state of the signing flow, with an expiry time | Not imported |
| `session-store` | 198 | `id` | Browser sessions of the GitHub login | Not imported |
| `metrics` | 5,644 | `metric_type` + `id` | Precomputed numbers for the metrics routes | Not imported: no caller (01) |
| `api-log` | 99 | `url` + `dt` | A request log, switched off in production | Not imported |
| `signatures-20210615T103530Z`, `signatures-backup-pre-migration-20210525T000000` | 37,296 and 31,368 | `signature_id` | Copies of the signatures table from 2021. No code names them | Not imported |

## What a signature row is

One table holds four kinds of record. A row is recognised by `signature_type` and by whether it names a company in `signature_user_ccla_company_id`.

| Kind | How a row is recognised | Rows | Signed and approved | Signed, not approved | Not signed |
|---|---|---:|---:|---:|---:|
| ICLA | `cla`, no company | 69,390 | 66,882 | 65 | 2,443 |
| Employee acknowledgement, old form | `cla`, with a company | 18,225 | 17,442 | 719 | 64 |
| Employee acknowledgement, new form | `ecla` | 13,927 | 13,813 | 114 | 0 |
| CCLA | `ccla`, the reference is a company | 4,373 | 3,217 | 11 | 1,145 |
| No type | | 2 | 0 | 0 | 2 |

- Nearly every row that was never signed has a DocuSign envelope id: 2,438 of the 2,443 ICLA rows and 1,128 of the 1,145 CCLA rows. They are requests that were started and not finished.
- The new form of the acknowledgement carries six attributes of its own (`company_id`, `company_name`, `company_sfid`, `project_id`, `project_name`, `project_sfid`) and its own spelling of the index attribute (`sig_type_signed_approved_id`).
- The invalidation attributes (`date_invalidated`, `invalidated_by`, `invalidation_reason`, `invalidation_note`) exist since 2026-09 and are on 109 rows.

## Who the signer is

The route list and the authorization model identify a person by the LF username. Today's rows mostly identify the signer by the GitHub account.

The user rows, by the identity they carry:

| Identity on the user row | Rows | Share |
|---|---:|---:|
| LF username, no GitHub or GitLab account | 175,421 | 71% |
| GitHub account, no LF username | 47,154 | 19% |
| LF username and GitHub account | 22,837 | 9% |
| E-mail addresses only | 3,147 | 1% |
| GitLab account, no LF username | 34 | <1% |
| Nothing | 51 | <1% |

- 82,627 user rows (33%) are referenced by a signature row. 166,017 (67%) are referenced by none.
- Of the 80,811 user rows with a signed and approved signature, 36,812 (46%) have an LF username and 65,257 (81%) a GitHub account.

The signed and approved rows, by what the signer's user row carries:

| Kind | Rows | LF username | GitHub account | Neither, and no GitLab account | `user_lf_username` on the signature row itself |
|---|---:|---:|---:|---:|---:|
| ICLA | 66,882 | 32,318 (48%) | 53,465 (80%) | 0 | 22,887 (34%) |
| Employee acknowledgement, old form | 17,442 | 6,323 (36%) | 15,617 (90%) | 496 | 2,728 (16%) |
| Employee acknowledgement, new form | 13,813 | 406 (3%) | 12,283 (89%) | 1,297 | 276 (2%) |

The share falls for new signatures: of the 11,667 ICLAs signed in 2026, 656 (6%) are on a user row with an LF username.

## Rows that point nowhere

| What | Rows | Of them signed and approved |
|---|---:|---:|
| A signature row whose user row does not exist | 14 | 9 |
| A signature row whose CLA Group row does not exist | 51 | 20 |
| A signature row whose company row does not exist | 137 | 113 |

## Quirks

| Quirk | Where | What the import does |
|---|---|---|
| Times are strings in six formats: with `Z`; with an offset (`+0000` or `+00:00`); without a zone; Go's form `2006-01-02 15:04:05.999999 +0000 UTC`; a date as `DD-MM-YYYY`; and epoch numbers | All tables. Go's form in `approvals.date_created` (72%), `DD-MM-YYYY` in `events.date_created` (69%) and `events.event_date`, no zone in `signatures.user_docusign_date_signed` (62%) | One parser, everything to UTC. A time without a zone needs a rule first |
| `date_created` is missing | 1,481 `signatures` rows. 1,174 rows carry `approx_date_created` from a later backfill | Keep the approximate date apart from a real one |
| One attribute with several types | `signature_acl`: string set 46%, list 34%, NULL 20%. `company_acl`: the same three | Read all three |
| NULL values next to absent attributes and empty strings | 17 attributes, eight of them in `signatures` | All three mean "no value" |
| The approval list is stored twice | As lists inside the CCLA row (`email_whitelist`, `domain_whitelist`, `github_whitelist`, `github_org_whitelist`, `gitlab_username_approval_list`, up to 816 entries) and as rows in `approvals`. Today's code writes both | One source of truth, and a comparison of the two (open point 1) |
| Employee acknowledgements in two forms | 18,225 rows in the old form, 13,927 in the new one | One target, two mappings (open point 2) |
| Attributes that exist only for DynamoDB queries | Nine lower-case copies (`*_lower`). Compound index attributes: `sigtype_signed_approved_id` and `sig_type_signed_approved_id`, `event_date_and_contains_pii`, four `company_*` attributes in `events` | Not imported. Postgres indexes replace them |
| Names copied into other rows | Project, company and CLA Group names in `signatures`, `events` and the request tables | Imported only in `events`, where they are the history. Elsewhere the id decides |
| Two spellings of one attribute | `Note` (16 rows) and `note` in `signatures` | Merge |
| Ids of two kinds in one attribute | `events.event_project_id`: UUID 72%, Salesforce id 28%. `ccla-whitelist-requests.user_github_id`: number 76%, UUID 24%. A few `user_github_username` values are UUIDs | Classify by shape. Report what fits neither |
| Ids that are not Salesforce ids of the expected kind | 262 of the 3,666 `companies.company_external_id` values and 21 of the 90 `project_sfid` values in `projects-cla-groups` are 18 characters that start with `lf`. Six more company ids are neither. `users.user_external_id` mixes Contact ids (`003`), Lead ids (`00Q`), `lf` ids and a few Account ids | Projects map to the v2 project uid and companies to the `b2b_org` uid. Every id that does not map is reported |
| Strings with spaces around them, and the words `None` or `null` as values | 6,019 values with spaces, 51 with such a word | Trim. Treat the words as "no value" in names and ids |
| `version` | `v1` or `v2` on most tables, with another meaning in each | Not imported as it is. Its meaning per table is part of the field mapping |
| A wrong id | A few `signature_project_id` values are not UUIDs | Report |
| Secrets and raw personal data inside rows | `gitlab-orgs.auth_info` (the group's OAuth token, encrypted by today's code), `session-store.values`, `signatures.user_docusign_raw_xml` (DocuSign's raw answer, on 36,586 rows, up to 12 KB each) | The token goes to the new service's secret handling, never into a plain column. The raw answer is not imported (open point 4) |

## Attributes per table

"Filled" counts the rows where the attribute has a value (NULL does not count). "Types" are DynamoDB's: S string, N number, BOOL, SS string set, L list, M map. In "Shape", `iso-z`, `iso-offset` and `iso-naive` are ISO times with `Z`, with an offset and without a zone; `date-space` is Go's form; `padded` is a string with spaces around it. Values are listed only for attributes that hold a type or a flag.

### `signatures`

105,917 rows. Key: `signature_id`. Indexes: 11. Stream: yes. 55 attributes.

Indexes: `project-signature-external-id-index` (signature_project_external_id), `signature-company-signatory-index` (signature_company_signatory_id), `signature-project-reference-index` (signature_project_id + signature_reference_id), `project-signature-date-index` (signature_project_id + date_modified), `project-signature-index` (signature_project_id), `signature-project-id-type-index` (signature_project_id + signature_type), `signature-user-ccla-company-index` (signature_user_ccla_company_id + signature_project_id), `reference-signature-index` (signature_reference_id), `signature-company-initial-manager-index` (signature_company_initial_manager_id), `signature-project-id-sigtype-signed-approved-id-index` (signature_project_id + sigtype_signed_approved_id), `reference-signature-search-index` (signature_project_id + signature_reference_name_lower).

| Attribute | Filled | Types | Shape | Named in code |
|---|---|---|---|---|
| `signature_id` | 105,917 (100%) | S | uuid 100%; max length 36 | both |
| `signature_project_id` | 105,915 (>99%) | S | uuid >99%, text <1%; max length 37 | both |
| `signature_reference_id` | 105,915 (>99%) | S | uuid 100%; max length 36 | both |
| `signature_reference_type` | 105,915 (>99%) | S | text 100%; max length 7; values: `user` 101,542, `company` 4,373 | both |
| `signature_signed` | 105,915 (>99%) | BOOL | values: `True` 102,262, `False` 3,653 | both |
| `signature_type` | 105,915 (>99%) | S | text 100%; max length 4; values: `cla` 87,615, `ecla` 13,927, `ccla` 4,373 | both |
| `signature_approved` | 105,911 (>99%) | BOOL | values: `True` 104,838, `False` 1,073 | both |
| `signature_document_major_version` | 105,888 (>99%) | N | numbers 0 to 5 | both |
| `date_modified` | 105,798 (>99%) | S | iso-offset 60%, iso-z 38%, iso-naive 2%, text <1%; dates 2019-02-17 to 2026-12-23; max length 32 | both |
| `date_created` | 104,436 (99%) | S | iso-offset 62%, iso-z 36%, iso-naive 2%, text <1%; dates 2019-02-17 to 2026-12-23; max length 32 | both |
| `sigtype_signed_approved_id` | 91,642 (87%) | S | text 100%; max length 53 | v3/v4 only |
| `signature_document_minor_version` | 82,567 (78%) | N | numbers 0 to 9 | both |
| `version` | 75,721 (71%) | S | text 100%; max length 2; values: `v1` 73,414, `v2` 2,307 | both |
| `user_email` | 71,906 (68%) | S 88%, NULL 12% | email-like >99%, text <1%; max length 66 | both |
| `signature_reference_name` | 64,214 (61%) | S | text 97%, email-like 2%, padded <1%, digits <1% (+2 more); max length 71 | both |
| `user_name` | 60,924 (58%) | S 84%, NULL 16% | text >99%, email-like <1%, padded <1%, digits <1% (+1 more); max length 52 | both |
| `signature_reference_name_lower` | 60,418 (57%) | S | text 97%, email-like 2%, padded <1%, digits <1% (+2 more); max length 71 | v3/v4 only |
| `user_github_username` | 59,213 (56%) | S 97%, NULL 3% | text >99%, digits <1%, uuid <1%; max length 36 | both |
| `user_docusign_date_signed` | 56,996 (54%) | S | iso-naive 62%, iso-offset 36%, iso-z 2%; dates 2021-01-04 to 2026-12-23; max length 31 | v3/v4 only |
| `signature_acl` | 56,732 (54%) | SS 46%, L 34%, NULL 20% | on average 1.02 entries, at most 12; element types S | both |
| `user_docusign_name` | 55,352 (52%) | S >99%, NULL <1% | text >99%, padded <1%, email-like <1%, digits <1% (+1 more); max length 67 | v3/v4 only |
| `signature_return_url` | 54,321 (51%) | S 80%, NULL 20% | url 100%; max length 121 | both |
| `signed_on` | 52,953 (50%) | S | iso-z >99%, iso-offset <1%, text <1%, iso-naive <1%; dates 2017-10-07 to 2026-12-23; max length 32 | v3/v4 only |
| `note` | 52,565 (50%) | S | text >99%, padded <1%; max length 332 | both |
| `signature_envelope_id` | 43,450 (41%) | S | uuid 100%; max length 36 | both |
| `signature_sign_url` | 42,942 (41%) | S | url 100%; max length 1735 | both |
| `signature_callback_url` | 42,854 (40%) | S | url 100%; max length 171 | v3/v4 only |
| `signature_return_url_type` | 40,000 (38%) | S | text 100%; max length 6; values: `Github` 39,304, `Gerrit` 688, `Gitlab` 8 | both |
| `user_docusign_raw_xml` | 36,586 (35%) | S | text >99%, padded <1%; max length 12216 | both |
| `signature_user_ccla_company_id` | 32,152 (30%) | S | uuid 100%; max length 36 | both |
| `user_lf_username` | 26,329 (25%) | S 66%, NULL 34% | text >99%, email-like <1%, digits <1%, none-string <1%; max length 34 | both |
| `auto_create_ecla` | 25,885 (24%) | BOOL | values: `False` 25,420, `True` 465 | v3/v4 only |
| `signature_embargo_acked` | 24,385 (23%) | BOOL | values: `True` 24,384, `False` 1 | both |
| `company_id` | 13,925 (13%) | S | uuid 100%; max length 36 | both |
| `company_name` | 13,925 (13%) | S | text >99%, padded <1%; max length 58 | both |
| `company_sfid` | 13,925 (13%) | S | salesforce-id >99%, text <1%; max length 18 | both |
| `project_id` | 13,925 (13%) | S | uuid 100%; max length 36 | both |
| `project_name` | 13,925 (13%) | S | text 100%; max length 59 | both |
| `project_sfid` | 13,925 (13%) | S | salesforce-id >99%, text <1%; max length 18 | both |
| `sig_type_signed_approved_id` | 13,925 (13%) | S | text 100%; max length 51 | v3/v4 only |
| `user_github_id` | 6,322 (6%) | S | digits 100%; max length 9 | both |
| `signatory_name` | 3,219 (3%) | S | text >99%, none-string <1%, email-like <1%, padded <1%; max length 38 | v3/v4 only |
| `signing_entity_name` | 2,009 (2%) | S | text >99%, padded <1%, digits <1%; max length 65 | both |
| `email_whitelist` | 1,639 (2%) | L | on average 5.2 entries, at most 816; element types S | both |
| `domain_whitelist` | 1,406 (1%) | L | on average 0.89 entries, at most 5; element types S | both |
| `approx_date_created` | 1,174 (1%) | S | iso-z 100%; dates 2024-03-09 to 2025-05-22; max length 20 | v3/v4 only |
| `github_whitelist` | 992 (<1%) | L | on average 3.29 entries, at most 476; element types S | both |
| `github_org_whitelist` | 377 (<1%) | L | on average 1.37 entries, at most 109; element types S | both |
| `date_invalidated` | 109 (<1%) | S | iso-z 100%; dates 2026-09-07 to 2026-12-21; max length 20 | v3/v4 only |
| `invalidated_by` | 109 (<1%) | S | text 100%; max length 20 | v3/v4 only |
| `invalidation_reason` | 84 (<1%) | S | text 100%; max length 45 | v3/v4 only |
| `invalidation_note` | 17 (<1%) | S | text 100%; max length 96 | v3/v4 only |
| `Note` | 16 (<1%) | S | text 100%; max length 100 | - |
| `gitlab_username_approval_list` | 13 (<1%) | L | on average 1.08 entries, at most 2; element types S | both |
| `user_gitlab_username` | 13 (<1%) | NULL >99%, S <1% | text 100%; max length 12 | both |

### `users`

248,644 rows. Key: `user_id`. Indexes: 7. Stream: yes. 18 attributes.

Indexes: `lf-email-index` (lf_email), `gitlab-username-index` (user_gitlab_username), `lf-username-index` (lf_username), `github-username-index` (user_github_username), `github-id-index` (user_github_id), `github-user-external-id-index` (user_external_id), `gitlab-id-index` (user_gitlab_id).

| Attribute | Filled | Types | Shape | Named in code |
|---|---|---|---|---|
| `user_id` | 248,644 (100%) | S | uuid 100%; max length 36 | both |
| `date_modified` | 248,566 (>99%) | S | iso-z 67%, iso-offset 33%, text <1%; dates 2019-02-16 to 2026-12-23; max length 31 | both |
| `version` | 248,546 (>99%) | S | text 100%; max length 2; values: `v1` 248,546 | both |
| `date_created` | 248,545 (>99%) | S | iso-z 66%, iso-offset 34%; dates 2019-02-16 to 2026-12-23; max length 31 | both |
| `user_emails` | 210,313 (85%) | SS | on average 1.45 entries, at most 23; element types S | both |
| `user_name` | 209,779 (84%) | S | text 99%, email-like <1%, padded <1%, digits <1% (+2 more); max length 121 | both |
| `lf_username` | 198,258 (80%) | S | text >99%, email-like <1%, digits <1%, none-string <1%; max length 39 | both |
| `lf_email` | 182,052 (73%) | S | email-like >99%, text <1%, padded <1%; max length 58 | both |
| `admin` | 164,184 (66%) | BOOL | values: `False` 163,782, `True` 402 | v3/v4 only |
| `user_external_id` | 146,654 (59%) | S | salesforce-id 66%, text 34%; max length 18 | v3/v4 only |
| `note` | 102,721 (41%) | S | text 99%, padded 1%; max length 5965 | both |
| `user_github_id` | 69,992 (28%) | N | numbers | both |
| `user_github_username` | 69,987 (28%) | S | text >99%, digits <1%, url <1%, uuid <1%; max length 36 | both |
| `user_company_id` | 21,964 (9%) | S | uuid 100%; max length 36 | both |
| `company_id` | 143 (<1%) | S | uuid 100%; max length 36 | both |
| `user_gitlab_id` | 34 (<1%) | N | numbers | both |
| `user_gitlab_username` | 34 (<1%) | S | text 100%; max length 22 | both |
| `lf_sub` | 19 (<1%) | S | text 100%; max length 24 | both |

### `companies`

3,821 rows. Key: `company_id`. Indexes: 3. Stream: yes. 14 attributes.

Indexes: `company-name-index` (company_name), `external-company-index` (company_external_id), `company-signing-entity-name-index` (signing_entity_name).

| Attribute | Filled | Types | Shape | Named in code |
|---|---|---|---|---|
| `company_id` | 3,821 (100%) | S | uuid 100%; max length 36 | both |
| `company_name` | 3,821 (100%) | S | text >99%, padded <1%, digits <1%, email-like <1% (+1 more); max length 92 | both |
| `date_created` | 3,821 (100%) | S | iso-z 69%, iso-offset 31%; dates 2019-04-19 to 2026-12-23; max length 31 | both |
| `date_modified` | 3,821 (100%) | S | iso-z 80%, iso-offset 20%; dates 2021-01-19 to 2026-12-23; max length 31 | both |
| `signing_entity_name` | 3,821 (100%) | S | text >99%, padded <1%, digits <1%, email-like <1% (+1 more); max length 92 | both |
| `version` | 3,821 (100%) | S | text 100%; max length 2; values: `v1` 2,955, `v2` 866 | both |
| `company_external_id` | 3,666 (96%) | S | salesforce-id 93%, text 7%; max length 18 | both |
| `note` | 3,241 (85%) | S 87%, NULL 13% | iso-naive 54%, text 46%, padded <1%; dates 2021-01-15 to 2026-10-06; max length 303 | both |
| `company_acl` | 2,591 (68%) | SS 66%, NULL 28%, L 7% | on average 1.65 entries, at most 27; element types S | both |
| `company_manager_id` | 1,702 (45%) | NULL 52%, S 48% | uuid 100%; max length 36 | both |
| `previous_company_external_id` | 901 (24%) | S | salesforce-id 67%, text 33%; max length 18 | v3/v4 only |
| `is_sanctioned` | some rows | BOOL | | both |
| `sanction_origin` | some rows | NULL, S | | both |
| `sanctioned_date` | some rows | NULL | | both |

### `projects`

83 rows. Key: `project_id`. Indexes: 4. Stream: yes. 20 attributes.

Indexes: `project-name-search-index` (project_name), `external-project-index` (project_external_id), `project-name-lower-search-index` (project_name_lower), `foundation-sfid-project-name-index` (foundation_sfid + project_name).

| Attribute | Filled | Types | Shape | Named in code |
|---|---|---|---|---|
| `date_created` | 83 (100%) | S | iso-z 72%, iso-offset 28%; dates 2019-04-15 to 2026-12-21; max length 31 | both |
| `date_modified` | 83 (100%) | S | iso-z 95%, iso-offset 5%; dates 2019-05-13 to 2026-12-21; max length 31 | both |
| `project_acl` | 83 (100%) | SS | on average 1.55 entries, at most 5; element types S | both |
| `project_ccla_enabled` | 83 (100%) | BOOL | values: `True` 78, `False` 5 | both |
| `project_ccla_requires_icla_signature` | 83 (100%) | BOOL | values: `False` 83 | both |
| `project_corporate_documents` | 83 (100%) | L | on average 1.17 entries, at most 5; element types M; keys: `document_major_version`, `document_name`, `document_content_type`, `document_tabs`, `document_minor_version`, `document_file_id`, `document_creation_date`, `document_legal_entity_name`, `document_preamble`, `document_s3_url`, `document_author_name` | both |
| `project_external_id` | 83 (100%) | S | salesforce-id 96%, text 4%; max length 18 | both |
| `project_icla_enabled` | 83 (100%) | BOOL | values: `True` 79, `False` 4 | both |
| `project_id` | 83 (100%) | S | uuid 100%; max length 36 | both |
| `project_individual_documents` | 83 (100%) | L | on average 1.17 entries, at most 5; element types M; keys: `document_major_version`, `document_name`, `document_content_type`, `document_tabs`, `document_minor_version`, `document_creation_date`, `document_legal_entity_name`, `document_preamble`, `document_file_id`, `document_s3_url`, `document_author_name` | both |
| `project_live` | 83 (100%) | BOOL | values: `True` 44, `False` 39 | v3/v4 only |
| `project_member_documents` | 83 (100%) | L | on average 0.01 entries, at most 1; element types M; keys: `document_major_version`, `document_name`, `document_tabs`, `document_content_type`, `document_minor_version`, `document_file_id`, `document_creation_date`, `document_s3_url`, `document_legal_entity_name`, `document_preamble` | both |
| `project_name` | 83 (100%) | S | text 99%, padded 1%; max length 59 | both |
| `project_name_lower` | 83 (100%) | S | text 99%, padded 1%; max length 59 | v3/v4 only |
| `version` | 83 (100%) | S | text 100%; max length 2; values: `v2` 81, `v1` 2 | both |
| `root_project_repositories_count` | 73 (88%) | N | numbers 0 to 1167 | v3/v4 only |
| `foundation_sfid` | 61 (73%) | S | salesforce-id 95%, text 5%; max length 18 | both |
| `project_template_id` | 50 (60%) | S | uuid 100%; max length 36 | v3/v4 only |
| `project_description` | 33 (40%) | S | text 100%; max length 135 | v3/v4 only |
| `note` | 11 (13%) | S | text 91%, padded 9%; max length 109 | both |

### `projects-cla-groups`

90 rows. Key: `project_sfid`. Indexes: 2. Stream: yes. 12 attributes.

Indexes: `foundation-sfid-index` (foundation_sfid), `cla-group-id-index` (cla_group_id).

| Attribute | Filled | Types | Shape | Named in code |
|---|---|---|---|---|
| `project_sfid` | 90 (100%) | S | salesforce-id 77%, text 23%; max length 18 | both |
| `cla_group_id` | 87 (97%) | S | uuid 100%; max length 36 | both |
| `cla_group_name` | 87 (97%) | S | text 100%; max length 59 | v3/v4 only |
| `foundation_name` | 87 (97%) | S | text 100%; max length 61 | v3/v4 only |
| `foundation_sfid` | 87 (97%) | S | salesforce-id 97%, text 3%; max length 18 | both |
| `project_name` | 87 (97%) | S | text 99%, padded 1%; max length 56 | both |
| `date_modified` | 85 (94%) | S | iso-z 96%, iso-offset 4%; dates 2020-10-14 to 2026-12-21; max length 31 | both |
| `repositories_count` | 82 (91%) | N | numbers 0 to 1167 | v3/v4 only |
| `date_created` | 80 (89%) | S | iso-z 72%, iso-offset 28%; dates 2020-03-29 to 2026-12-21; max length 31 | both |
| `version` | 80 (89%) | S | text 100%; max length 2; values: `v1` 80 | both |
| `note` | 70 (78%) | S | text 100%; max length 112 | both |
| `project_external_id` | 0 (0%) | NULL |  | both |

### `repositories`

4,044 rows. Key: `repository_id`. Indexes: 8. Stream: yes. 17 attributes.

Indexes: `project-repository-index` (repository_project_id), `repository-organization-name-index` (repository_organization_name), `project-sfid-repository-organization-name-index` (project_sfid + repository_organization_name), `repository-name-index` (repository_name), `sfdc-repository-index` (repository_sfdc_id), `external-repository-index` (repository_external_id), `project-sfid-repository-index` (project_sfid), `repository-type-index` (repository_type).

| Attribute | Filled | Types | Shape | Named in code |
|---|---|---|---|---|
| `date_created` | 4,044 (100%) | S | iso-z 75%, iso-offset 25%; dates 2019-07-25 to 2026-12-21; max length 31 | both |
| `date_modified` | 4,044 (100%) | S | iso-z 78%, iso-offset 22%; dates 2020-08-27 to 2026-12-21; max length 31 | both |
| `enabled` | 4,044 (100%) | BOOL | values: `True` 3,639, `False` 405 | both |
| `repository_id` | 4,044 (100%) | S | uuid 100%; max length 36 | both |
| `repository_name` | 4,044 (100%) | S | text 100%; max length 70 | both |
| `repository_organization_name` | 4,044 (100%) | S | text 100%; max length 31 | both |
| `repository_type` | 4,044 (100%) | S | text 100%; max length 6; values: `github` 4,005, `gitlab` 39 | both |
| `repository_url` | 4,044 (100%) | S | url 100%; max length 89 | both |
| `version` | 4,044 (100%) | S | text 100%; max length 2; values: `v1` 4,044 | both |
| `note` | 4,042 (>99%) | S | text 100%; max length 488 | both |
| `repository_external_id` | 4,015 (>99%) | S | digits 100%; max length 10 | both |
| `repository_project_id` | 3,843 (95%) | S | uuid 100%; max length 36 | both |
| `project_sfid` | 3,831 (95%) | S | salesforce-id 96%, text 4%; max length 18 | both |
| `repository_sfdc_id` | 3,831 (95%) | S | salesforce-id >99%, text <1%; max length 18 | both |
| `is_remote_deleted` | 1,252 (31%) | BOOL | values: `False` 1,066, `True` 186 | v3/v4 only |
| `was_cla_enforced` | 1,252 (31%) | BOOL | values: `False` 1,180, `True` 72 | v3/v4 only |
| `repository_full_path` | 39 (<1%) | NULL 99%, S 1% | text 100%; max length 68 | v3/v4 only |

### `github-orgs`

119 rows. Key: `organization_name`. Indexes: 3. Stream: yes. 15 attributes.

Indexes: `organization-name-lower-search-index` (organization_name_lower), `project-sfid-organization-name-index` (project_sfid + organization_name), `github-org-sfid-index` (organization_sfid).

| Attribute | Filled | Types | Shape | Named in code |
|---|---|---|---|---|
| `organization_name` | 119 (100%) | S | text 100%; max length 31 | both |
| `branch_protection_enabled` | 117 (98%) | BOOL | values: `False` 99, `True` 18 | both |
| `date_created` | 117 (98%) | S | iso-offset 91%, iso-z 9%; dates 2019-07-25 to 2026-10-14; max length 31 | both |
| `date_modified` | 117 (98%) | S | iso-offset 53%, iso-z 47%; dates 2021-06-10 to 2026-10-14; max length 31 | both |
| `enabled` | 117 (98%) | BOOL | values: `True` 116, `False` 1 | both |
| `organization_name_lower` | 117 (98%) | S | text 100%; max length 31 | both |
| `organization_sfid` | 117 (98%) | S | salesforce-id 98%, text 2%; max length 18 | both |
| `project_sfid` | 117 (98%) | S | salesforce-id 89%, text 11%; max length 18 | both |
| `version` | 117 (98%) | S | text 100%; max length 2; values: `v1` 117 | both |
| `auto_enabled` | 113 (95%) | BOOL | values: `False` 65, `True` 48 | both |
| `organization_installation_id` | 113 (95%) | N | numbers | both |
| `auto_enabled_cla_group_id` | 50 (42%) | S | uuid 98%, empty 2%; max length 36 | v3/v4 only |
| `skip_cla` | 21 (18%) | M | on average 1.0 entries, at most 1; the keys are data | both |
| `enable_co_authors` | 16 (13%) | M | on average 1.0 entries, at most 1; the keys are data | both |
| `note` | 5 (4%) | S | padded 100%; max length 88 | both |

### `gitlab-orgs`

5 rows. Key: `organization_id`. Indexes: 7. Stream: yes. 19 attributes.

Indexes: `gitlab-external-group-id-index` (external_gitlab_group_id), `gitlab-org-url-index` (organization_url), `gitlab-project-sfid-organization-name-index` (project_sfid + organization_name), `gitlab-organization-name-lower-search-index` (organization_name_lower), `gitlab-full-path-index` (organization_full_path), `gitlab-org-sfid-index` (organization_sfid), `gitlab-project-sfid-index` (project_sfid).

| Attribute | Filled | Types | Shape | Named in code |
|---|---|---|---|---|
| `auth_expiry_time` | 5 (100%) | N | numbers 1708006989 to 1797901731 | v3/v4 only |
| `auth_info` | 5 (100%) | S | text 100%; max length 492 | v3/v4 only |
| `auth_state` | 5 (100%) | S | uuid 100%; max length 36 | v3/v4 only |
| `auto_enabled` | 5 (100%) | BOOL | values: `False` 3, `True` 2 | both |
| `branch_protection_enabled` | 5 (100%) | BOOL | values: `False` 3, `True` 2 | both |
| `date_created` | 5 (100%) | S | iso-z 100%; dates 2022-05-25 to 2024-02-15; max length 20 | both |
| `date_modified` | 5 (100%) | S | iso-z 100%; dates 2024-02-15 to 2026-12-21; max length 20 | both |
| `enabled` | 5 (100%) | BOOL | values: `True` 5 | both |
| `external_gitlab_group_id` | 5 (100%) | N | numbers | v3/v4 only |
| `organization_full_path` | 5 (100%) | S | text 100%; max length 19 | v3/v4 only |
| `organization_id` | 5 (100%) | S | uuid 100%; max length 36 | both |
| `organization_name` | 5 (100%) | S | text 100%; max length 19 | both |
| `organization_name_lower` | 5 (100%) | S | text 100%; max length 19 | both |
| `organization_sfid` | 5 (100%) | S | salesforce-id 100%; max length 18 | both |
| `organization_url` | 5 (100%) | S | url 100%; max length 45 | v3/v4 only |
| `project_sfid` | 5 (100%) | S | salesforce-id 100%; max length 18 | both |
| `version` | 5 (100%) | S | text 100%; max length 2; values: `v1` 5 | both |
| `auto_enabled_cla_group_id` | 2 (40%) | S | uuid 100%; max length 36 | v3/v4 only |
| `note` | 2 (40%) | S | text 100%; max length 116 | both |

### `gerrit-instances`

6 rows. Key: `gerrit_id`. Indexes: 3. Stream: yes. 12 attributes.

Indexes: `gerrit-name-index` (gerrit_name), `gerrit-project-id-index` (project_id), `gerrit-project-sfid-index` (project_sfid).

| Attribute | Filled | Types | Shape | Named in code |
|---|---|---|---|---|
| `date_created` | 6 (100%) | S | iso-offset 83%, iso-z 17%; dates 2019-04-23 to 2022-01-18; max length 31 | both |
| `date_modified` | 6 (100%) | S | iso-offset 83%, iso-z 17%; dates 2019-04-23 to 2022-01-18; max length 31 | both |
| `gerrit_id` | 6 (100%) | S | uuid 100%; max length 36 | both |
| `gerrit_name` | 6 (100%) | S | text 100%; max length 15 | both |
| `group_id_ccla` | 6 (100%) | S | digits 100%; max length 4 | both |
| `group_id_icla` | 6 (100%) | S | digits 100%; max length 4 | both |
| `group_name_ccla` | 6 (100%) | S | text 100%; max length 17 | both |
| `group_name_icla` | 6 (100%) | S | text 100%; max length 17 | both |
| `project_id` | 6 (100%) | S | uuid 100%; max length 36 | both |
| `version` | 6 (100%) | S | text 100%; max length 2; values: `v1` 5, `v2` 1 | both |
| `gerrit_url` | 4 (67%) | S | url 100%; max length 27 | both |
| `project_sfid` | 1 (17%) | S | salesforce-id 100%; max length 18 | both |

### `approvals`

14,797 rows. Key: `approval_id`. Indexes: 4. Stream: yes. 13 attributes.

Indexes: `date-added-index` (date_added), `approval-criteria-index` (approval_criteria), `signature-id-index` (signature_id), `approval-name-index` (approval_name).

| Attribute | Filled | Types | Shape | Named in code |
|---|---|---|---|---|
| `active` | 14,797 (100%) | BOOL | values: `True` 11,218, `False` 3,579 | v3/v4 only |
| `approval_criteria` | 14,797 (100%) | S | text 100%; max length 14; values: `email` 9,513, `githubUsername` 3,522, `domain` 1,165, `githubOrg` 576, `gitlabUsername` 21 | v3/v4 only |
| `approval_id` | 14,797 (100%) | S | uuid 100%; max length 36 | v3/v4 only |
| `approval_name` | 14,797 (100%) | S | email-like 62%, text 38%, digits <1%, padded <1% (+1 more); max length 49 | v3/v4 only |
| `company_id` | 14,797 (100%) | S | uuid 100%; max length 36 | both |
| `date_added` | 14,797 (100%) | S | iso-z 71%, iso-offset 29%; dates 2019-04-19 to 2026-12-23; max length 31 | v3/v4 only |
| `date_created` | 14,797 (100%) | S | date-space 72%, iso-z 28%; dates 2024-04-15 to 2026-12-23; max length 36 | both |
| `date_modified` | 14,797 (100%) | S | date-space 71%, iso-z 29%; dates 2024-04-15 to 2026-12-23; max length 36 | both |
| `note` | 14,797 (100%) | S | text 100%; max length 134 | both |
| `project_id` | 14,797 (100%) | S | uuid 100%; max length 36 | both |
| `signature_id` | 14,797 (100%) | S | uuid 100%; max length 36 | both |
| `approval_company_name` | 11,954 (81%) | S 81%, NULL 19% | text >99%, padded <1%, empty <1%, digits <1%; max length 71 | v3/v4 only |
| `date_removed` | 3,598 (24%) | NULL 76%, S 24% | iso-z 100%; dates 2024-04-16 to 2026-12-15; max length 20 | v3/v4 only |

### `ccla-whitelist-requests`

252 rows. Key: `request_id`. Indexes: 2. Stream: no. 15 attributes.

Indexes: `company-id-project-id-index` (company_id + project_id), `ccla-approval-list-request-project-id-index` (project_id).

| Attribute | Filled | Types | Shape | Named in code |
|---|---|---|---|---|
| `company_name` | 252 (100%) | S | text 100%; max length 50 | both |
| `date_created` | 252 (100%) | S | iso-z 71%, iso-offset 29%; dates 2020-04-28 to 2022-05-10; max length 31 | both |
| `date_modified` | 252 (100%) | S | iso-z 79%, iso-offset 21%; dates 2020-09-10 to 2026-12-21; max length 31 | both |
| `project_name` | 252 (100%) | S | text 100%; max length 40 | both |
| `request_id` | 252 (100%) | S | uuid 100%; max length 36 | both |
| `request_status` | 252 (100%) | S | text 100%; max length 8; values: `approved` 137, `pending` 100, `rejected` 14, `denied` 1 | both |
| `user_emails` | 252 (100%) | SS | on average 1.0 entries, at most 1; element types S | both |
| `version` | 252 (100%) | S | text 100%; max length 2; values: `v1` 252 | both |
| `user_github_id` | 221 (88%) | S | digits 76%, uuid 24%; max length 36 | both |
| `user_github_username` | 221 (88%) | S | text 100%; max length 25 | both |
| `company_id` | 198 (79%) | S | uuid 100%; max length 36 | both |
| `project_external_id` | 198 (79%) | S | salesforce-id 100%; max length 18 | both |
| `project_id` | 198 (79%) | S | uuid 100%; max length 36 | both |
| `user_id` | 198 (79%) | S | uuid 100%; max length 36 | both |
| `user_name` | 198 (79%) | S | text 100%; max length 48 | both |

### `cla-manager-requests`

120 rows. Key: `request_id`. Indexes: 3. Stream: yes. 15 attributes.

Indexes: `cla-manager-requests-company-project-index` (company_id + project_id), `cla-manager-requests-project-index` (project_id), `cla-manager-requests-external-company-project-index` (company_external_id + project_external_id).

| Attribute | Filled | Types | Shape | Named in code |
|---|---|---|---|---|
| `company_id` | 120 (100%) | S | uuid 100%; max length 36 | both |
| `company_name` | 120 (100%) | S | text 100%; max length 37 | both |
| `date_created` | 120 (100%) | S | iso-z 97%, iso-offset 3%; dates 2020-05-07 to 2026-10-08; max length 31 | both |
| `date_modified` | 120 (100%) | S | iso-z 98%, iso-offset 2%; dates 2020-05-14 to 2026-10-08; max length 31 | both |
| `project_external_id` | 120 (100%) | S | salesforce-id 100%; max length 18 | both |
| `project_id` | 120 (100%) | S | uuid 100%; max length 36 | both |
| `project_name` | 120 (100%) | S | text 100%; max length 54 | both |
| `request_id` | 120 (100%) | S | uuid 100%; max length 36 | both |
| `status` | 120 (100%) | S | text 100%; max length 8; values: `approved` 87, `pending` 23, `denied` 10 | both |
| `user_email` | 120 (100%) | S | email-like 100%; max length 41 | both |
| `user_id` | 120 (100%) | S | text 100%; max length 18 | both |
| `user_name` | 120 (100%) | S | text 98%, email-like 2%; max length 30 | both |
| `company_external_id` | 79 (66%) | S | salesforce-id 100%; max length 18 | both |
| `user_external_id` | 7 (6%) | S | text 71%, salesforce-id 29%; max length 18 | v3/v4 only |
| `version` | 4 (3%) | S | text 100%; max length 2; values: `v1` 4 | both |

### `company-invites`

452 rows. Key: `company_invite_id`. Indexes: 1. Stream: yes. 11 attributes.

Indexes: `requested-company-index` (requested_company_id).

| Attribute | Filled | Types | Shape | Named in code |
|---|---|---|---|---|
| `company_invite_id` | 452 (100%) | S | uuid 100%; max length 36 | v3/v4 only |
| `requested_company_id` | 452 (100%) | S | uuid 100%; max length 36 | v3/v4 only |
| `user_id` | 452 (100%) | S | uuid 100%; max length 36 | both |
| `date_created` | 440 (97%) | S | iso-z 98%, iso-offset 2%; dates 2020-05-06 to 2026-11-11; max length 31 | both |
| `date_modified` | 440 (97%) | S | iso-z 98%, iso-offset 2%; dates 2020-05-06 to 2026-11-11; max length 31 | both |
| `status` | 429 (95%) | S | text 100%; max length 8; values: `approved` 206, `pending` 199, `rejected` 24 | both |
| `user_lf_user_name` | 379 (84%) | S | text 100%; max length 22 | v3/v4 only |
| `user_name` | 367 (81%) | S | text 94%, email-like 6%; max length 30 | both |
| `user_github_id` | 26 (6%) | S | digits 100%; max length 8 | both |
| `user_github_username` | 24 (5%) | S | text 100%; max length 11 | both |
| `version` | 11 (2%) | S | text 100%; max length 2; values: `v1` 11 | both |

### `events`

153,759 rows. Key: `event_id`. Indexes: 14. Stream: yes. 36 attributes.

Indexes: `company-sfid-cla-group-id-event-time-epoch-index` (company_sfid_cla_group_id + event_time_epoch), `event-foundation-sfid-event-time-epoch-index` (event_parent_project_sfid + event_time_epoch), `event-date-and-contains-pii-event-time-epoch-index` (event_date_and_contains_pii + event_time_epoch), `event-project-external-id-event-time-epoch-index` (event_project_id + event_time_epoch), `event-user-id-index` (event_user_id), `event-project-id-event-time-epoch-index` (event_project_id + event_time_epoch), `company-id-event-type-index` (company_id + event_type), `company-sfid-project-id-event-time-epoch-index` (company_sfid_project_id + event_time_epoch), `company-sfid-foundation-sfid-event-time-epoch-index` (company_sfid_foundation_sfid + event_time_epoch), `event-project-sfid-event-type-index` (event_project_sfid + event_type), `company-id-external-project-id-event-epoch-time-index` (company_id_external_project_id + event_time_epoch), `event-cla-group-id-event-time-epoch-index` (event_cla_group_id + event_time_epoch), `event-company-sfid-event-data-lower-index` (event_company_sfid + event_data_lower), `event-type-index` (event_type).

| Attribute | Filled | Types | Shape | Named in code |
|---|---|---|---|---|
| `event_id` | 153,759 (100%) | S | uuid 100%; max length 36 | both |
| `event_time` | 153,759 (100%) | S | iso-z 69%, iso-offset 31%; dates 2020-08-26 to 2026-12-23; max length 31 | both |
| `event_time_epoch` | 153,759 (100%) | N | numbers 1598467914 to 1798008668 | both |
| `event_data` | 153,750 (>99%) | S | text >99%, padded <1%, url <1%; max length 2454 | both |
| `event_data_lower` | 153,704 (>99%) | S | text >99%, padded <1%, url <1%; max length 2454 | both |
| `date_created` | 153,526 (>99%) | S | text 69%, iso-offset 31%; dates 2020-08-26 to 2026-12-23; max length 31 | both |
| `date_modified` | 153,526 (>99%) | S | text 69%, iso-offset 31%; dates 2020-08-27 to 2026-12-23; max length 31 | both |
| `contains_pii` | 152,780 (>99%) | BOOL | values: `True` 107,281, `False` 45,499 | both |
| `event_date` | 152,780 (>99%) | S | text 100%; max length 10 | both |
| `event_date_and_contains_pii` | 152,780 (>99%) | S | text 100%; max length 16 | both |
| `event_type` | 152,780 (>99%) | S | text 100%; max length 38 | both |
| `event_summary` | 152,389 (>99%) | S | text >99%, padded <1%, url <1%; max length 2062 | both |
| `event_user_id` | 146,362 (95%) | S | uuid 97%, text 3%, salesforce-id <1%; max length 39 | both |
| `event_user_name` | 131,046 (85%) | S | text 94%, email-like 6%, padded <1%, digits <1% (+1 more); max length 135 | v3/v4 only |
| `event_user_name_lower` | 131,046 (85%) | S | text 94%, email-like 6%, padded <1%, digits <1% (+1 more); max length 135 | v3/v4 only |
| `event_project_sfid` | 96,502 (63%) | S | salesforce-id 98%, text 2%, uuid <1%; max length 36 | both |
| `event_cla_group_name` | 91,874 (60%) | S | text >99%, padded <1%; max length 59 | both |
| `event_cla_group_name_lower` | 91,874 (60%) | S | text >99%, padded <1%; max length 59 | both |
| `event_project_name` | 75,156 (49%) | S | text >99%, padded <1%; max length 61 | both |
| `event_project_name_lower` | 75,156 (49%) | S | text >99%, padded <1%; max length 61 | both |
| `event_lf_username` | 69,765 (45%) | S | text >99%, email-like <1%, digits <1%; max length 39 | v3/v4 only |
| `event_company_name` | 69,400 (45%) | S | text >99%, padded <1%, digits <1%, none-string <1% (+1 more); max length 65 | both |
| `event_company_name_lower` | 69,400 (45%) | S | text >99%, padded <1%, digits <1%, none-string <1% (+1 more); max length 65 | both |
| `event_cla_group_id` | 68,633 (45%) | S | uuid 100%; max length 36 | both |
| `foundation_sfid` | 58,056 (38%) | S | salesforce-id >99%, text <1%; max length 18 | both |
| `event_sf_project_name` | 58,052 (38%) | S | text >99%, padded <1%; max length 56 | v3/v4 only |
| `event_company_sfid` | 49,423 (32%) | S | salesforce-id 97%, text 3%; max length 18 | both |
| `event_company_id` | 48,173 (31%) | S | uuid >99%, salesforce-id <1%, text <1%; max length 36 | both |
| `version` | 47,676 (31%) | S | text 100%; max length 2; values: `v1` 47,676 | both |
| `event_project_id` | 45,984 (30%) | S | uuid 72%, salesforce-id 28%, text <1%; max length 36 | both |
| `company_sfid_cla_group_id` | 33,508 (22%) | S | text 100%; max length 55 | v3/v4 only |
| `company_sfid_foundation_sfid` | 27,085 (18%) | S | text 100%; max length 37 | v3/v4 only |
| `event_parent_project_sfid` | 26,205 (17%) | S | salesforce-id >99%, text <1%; max length 18 | v3/v4 only |
| `event_parent_project_name` | 26,203 (17%) | S | text 100%; max length 61 | v3/v4 only |
| `company_id_external_project_id` | 21,933 (14%) | S | text 100%; max length 73 | v3/v4 only |
| `company_sfid_project_id` | 12,770 (8%) | S | text 100%; max length 55 | v3/v4 only |

### `user-permissions`

45 rows. Key: `username`. Indexes: 0. Stream: yes. 6 attributes.

| Attribute | Filled | Types | Shape | Named in code |
|---|---|---|---|---|
| `date_created` | 45 (100%) | S | iso-offset 100%; dates 2019-02-17 to 2021-09-30; max length 31 | both |
| `date_modified` | 45 (100%) | S | iso-offset 100%; dates 2019-02-17 to 2021-09-30; max length 31 | both |
| `projects` | 45 (100%) | SS | on average 3.11 entries, at most 26; element types S | both |
| `username` | 45 (100%) | S | text 100%; max length 16 | both |
| `version` | 45 (100%) | S | text 100%; max length 2; values: `v1` 45 | both |
| `note` | 3 (7%) | S | text 100%; max length 32 | both |

## First reading for the schema

These follow from the numbers. They are decided in the schema document, not here.

- **Lists inside a row become tables.** The CLA Managers of a CCLA (`signature_acl`), a user's e-mail addresses (`user_emails`, up to 23) and accounts, the document versions of a CLA Group (up to 5 for each CLA type). Approval list entries are rows already.
- **Today's ids stay.** Links, PDFs and DocuSign envelopes refer to them. Only `projects-cla-groups` and `github-orgs` have a key that is not a UUID.
- **Two signature tables.** ICLAs and acknowledgements in one, CCLAs in another, as `cla_signature` and `ccla` in 02.
- **No columns for** the derived attributes and `version`, and none for the copied names outside `events`, where they are the history.

## Open points

| # | Point | Proposal | Decision |
|---|---|---|---|
| 1 | The approval list is stored twice | The lists inside the CCLA row are the source of who is approved, because both backends decide from them; `approvals` adds the dates and the removed entries. The two disagree on about 1,200 of the 3,218 approved CCLAs: 3,973 entries are in a row list and not active in `approvals` | Decided 2026-12-29 |
| 2 | Employee acknowledgements exist in two forms | One target table. Both mappings are part of the field mapping | Agreed 2026-12-29 |
| 3 | 2,443 ICLA and 1,145 CCLA requests were never signed | Not imported as signatures. The report lists the 82 unsigned rows whose stored DocuSign answer says Completed (64 CCLAs, 34 of them switched off on purpose in #3958, and 18 ICLAs). A `signed_on` alone does not mean signed: 262 unsigned ICLA rows have one and no DocuSign answer | Decided 2026-12-29 |
| 4 | `user_docusign_raw_xml` | Not imported. DynamoDB stays as the archive (plan M5). Only the `EnvelopeID` inside it is read: it feeds `docusign_envelope_id` when the row has an answer (it differs from `signature_envelope_id` on 3,367 signed rows, all Completed) | Decided 2026-12-29 |
| 5 | Two thirds of the user rows are referenced by no signature | Import a user row only when a signature, a request, an approval or a CLA Manager list refers to it. Everyone else gets the contributor record on the first call to `/cla/me` (01) | Agreed 2026-12-29 |
| 6 | A signature needs its signer's LF username. 46% of the signers have one on their user row, and 6% of this year's ICLA signers | `users.username` is set only when the stored `lf_username` is an LF account at the auth service and that account holds one of the row's addresses or the same GitHub account; no lookup by e-mail (wrong in about 4% of the known cases); every dropped value is listed. 19,284 of the 36,826 signer rows with a value are no LF account, so about 21% of the signers keep a username; 98% of the rest have a GitHub or GitLab account id and get it when they next prove the account | Decided 2026-12-29 |
| 7 | 1,793 signed acknowledgements are on a user row with no LF username and no GitHub or GitLab account | All 1,793 are imported, with no lookup: 1,286 keep the e-mail address they were approved by; 504 (on 418 user rows with a GitHub login and no id, all from the 2021 migration) are imported without an account and listed in the report | Decided 2026-12-29 |
| 8 | One Account can have several company rows: 3,821 rows for 3,354 Accounts | The signing entity name is kept with the CCLA: the first that exists of `signing_entity_name` (1,142 of the 3,229 signed CCLAs), `signature_reference_name` and the signing entity's name | Decided 2026-12-29 |
| 9 | `ccla-whitelist-requests`, `company-invites`, `user-permissions` | Not imported | Agreed 2026-12-29 |
| 10 | Signature rows point 202 times at a user, CLA Group or company row that does not exist | Quarantine and report, as Mentorship does: 113 signed rows with no company row (2019 to 2021), 38 with no CLA Group, 12 with no user row; the quarantine records the id and the reason, not a copy of the row | Decided 2026-12-29 |
