<!-- Copyright The Linux Foundation and each contributor to LFX. -->
<!-- SPDX-License-Identifier: MIT -->

# EasyCLA backend

Go module `github.com/linuxfoundation/lfx-easycla/backend`: the schema (`db/migrations`), the migration runner (`cmd/migrate`) and the import from today's EasyCLA (`cmd/import`).

## Import from today's EasyCLA

`cmd/import` reads the `cla-<stage>-*` DynamoDB tables (scan only, nothing is ever written there) and upserts the rows into the `easycla` schema by their ids, so it can run at any time:

- an interrupted table continues from its checkpoint (`import_checkpoints`, keyed by stage and pass, so a `dev` checkpoint is never resumed by a `prod` run);
- a finished table is scanned again on the next run and refreshed in place;
- `--clean` empties every table of the schema first and imports everything again;
- `--dry-run` reads and converts without a write; `--limit N` stops each table after N rows;
- a row the schema cannot take is recorded in `import_quarantine` by id and reason, never as a copy.

Configuration is the environment only: `DATABASE_DSN` (or `DB_*`), `EASYCLA_STAGE`, and the standard AWS variables. `import.env.example` lists them; a filled copy goes to `import.env.secret`, which git ignores.

```
make migrate
make import ARGS="--tables projects,users --limit 200"
make import-clean
```

### Passes

In this order, parents before children; `--tables` takes these names.

| Pass | Source table | Writes |
|---|---|---|
| `projects` | `projects` | `cla_groups`, `cla_group_documents` (id = `uuid5` of group, type, version, creation date) |
| `projects-cla-groups` | `projects-cla-groups` | `cla_group_projects` (id = `uuid5` of the legacy project id) |
| `users` | `users` | `users`, `user_identities`, `user_emails` |
| `companies` | `companies` | `signing_entities` (`b2b_org_uid` only for an 18-character Account id) |
| `signatures:ccla` | `signatures` (type `ccla`, signed) | `cclas`, `ccla_managers` (from `signature_acl`), the approval lists inside the row as active `approval_list_entries` |
| `approvals` | `approvals` | `approval_list_entries` (own id and dates; active only when the CCLA's list carries the value) |
| `signatures:user` | `signatures` (types `cla`, `ecla`, signed) | `signatures` (`icla`, or `acknowledgement` under the company's approved CCLA) |
| `cla-manager-requests` | `cla-manager-requests` | `ccla_manager_requests` |
| `repositories` | `repositories` | `repositories` |
| `github-orgs` | `github-orgs` | `github_organizations` (id = `uuid5` of the name in lower case) |
| `gitlab-orgs` | `gitlab-orgs` | `gitlab_groups` (the OAuth token is not imported) |
| `gerrit-instances` | `gerrit-instances` | `gerrit_instances` |
| `events` | `events` | `activity_events` (legacy ids in `legacy`) |

The mapping of every attribute, and the rules behind it, are in [docs/rewrite/04-data-design.md](../docs/rewrite/04-data-design.md). Rules the import applies: `signed_on` is the stored one, then DocuSign's (Pacific time when it has no zone), then the creation time; the envelope id comes from the stored DocuSign answer when the row has one; `signed_via` and the signer's GitHub id come from the `github:`/`gitlab:` entries of `signature_acl` first; an unsigned row whose DocuSign answer says Completed is quarantined, other unsigned rows are skipped quietly.

### Not done yet

- The v2 project uid (`project_uid`, `foundation_project_uid`) is not looked up: the legacy Salesforce ids carry the rows until the mapping lookup is wired.
- Usernames are imported as stored (`users.username`, `ccla_managers`, `requester_username`); the auth-service check of the design (03, open point 6, and the CLA Manager rule) comes later and a later run applies it.
- Of a CCLA signed twice the row scanned first is kept and the other is quarantined (`signed twice`); the rule that prefers the row with the approval list is not applied yet.
- Of repeated approval entries the one scanned first is kept (`repeated entry`), not the oldest.
- The signed PDFs are not copied; `signed_document_key` holds today's key.
- The sanction status of a company is imported as stored.
