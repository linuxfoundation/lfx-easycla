<!-- Copyright The Linux Foundation and each contributor to LFX. -->
<!-- SPDX-License-Identifier: MIT -->

# EasyCLA backend

`cmd/migrate` applies the embedded PostgreSQL migrations. `cmd/import` reads twelve legacy DynamoDB tables into the `easycla` schema. The source permissions are `DescribeTable` and `Scan`. Only PostgreSQL receives writes. The importer sends read requests to NATS and publishes no search or permission changes.

## Rehearse locally

Use Go 1.26 and a private PostgreSQL 17 database owned by the importing user. Copy `import.env.example` to the ignored `import.env.secret`. Set the stage, AWS profile, database and a trusted NATS endpoint for the **same** environment. The Makefile sources this file. Keep the two stages in separate databases.

```sh
make migrate
make import-dry-run ARGS="--tables projects --limit 10"
make import
make import
```

- A dry run performs conversions without PostgreSQL or writes. It cannot test foreign keys. Omitting `NATS_URL` skips directory verification only on a dry run.
- `--tables` accepts pass names from the table below. Parents must already be present when importing a subset. `--limit N` stops after N scanned rows **per pass** and leaves checkpoints alone. Selection still reads the required projections to choose consistent winners.
- Each full page commits the service rows, issues and typed DynamoDB continuation key together. Repeat the command to resume an interrupted pass. Completed passes rescan. A database advisory lock prevents competing importers.
- The reader uses consistent scans. `EASYCLA_IMPORT_ON_DEMAND_RCU` targets 256 read units per second by default (range 1 to 1024). Start low and check CloudWatch read throttles and application latency before increasing it. The reader paces pages by consumed capacity, allowing for time already spent processing them. A single page can burst. Provisioned tables stay at half their read capacity or 256 units, whichever is lower.
- `--clean` is destructive. It truncates the service tables after checking sources, company links, account lookups and project mappings, resets import checkpoints and issues, and requires a complete import. A failure after truncation leaves a partial database. Resume without `--clean`. Ordinary reruns refresh existing keys. Use a final clean load with the legacy writers stopped to account for deleted source rows. DynamoDB scans do not provide a multi-table snapshot.

## Plan the write freeze

LF account reads are limited to one per second. Allow at least 11 hours for 40,000 distinct usernames, plus manager checks and table scans. Fresh verification is the default. If the migration owner accepts a limited age for signer decisions, do the slow part before the freeze in the same private target database.

```sh
make migrate
make import ARGS="--prepare-users --user-check-ttl=24h"
```

Preparation writes only import bookkeeping. Check the completed `users:checks` report. The optional cache holds the source user ID, a fingerprint of the matching inputs, the verdict, whether a match relied only on a GitHub login, and the time of the check. No account profiles are stored. Repeat the command to resume. Entries are reusable only with identical evidence and a matching stage, within the requested age (1 second to 24 hours). The importer checks the age and fingerprint during signer selection, before it queues live lookups for changed, new or expired evidence. Reusing a decision never refreshes its timestamp. Managers and requesters are checked in the current run. A lookup error stops the run.

The `github_only` count in `user_checks` is part of `matched`. A verified email takes precedence. [Migration 005](db/migrations/005_user_check_evidence.up.sql) leaves the method unknown for old checks. The importer refreshes an older positive decision if the row could have matched by GitHub login. The users pass records a warning for each such match, including merged rows. Review these source IDs in `import_quarantine` before cutover. A GitHub login can change owners.

After stopping all legacy writers and confirming the target can be emptied, run the clean load and a replay. Omit the TTL to check every signer afresh. Watch the clock if reusing the checks, since the oldest may expire before the replay.

```sh
make import-clean ARGS="--user-check-ttl=24h"
make import ARGS="--user-check-ttl=24h"
```

## Check the result

Keep writers stopped and save the comparison with the import logs. The command needs DynamoDB reads and a read-only Postgres transaction. It rescans all twelve tables and exits nonzero for an incomplete import or differences. Use a fresh output file for each run.

```sh
make verify ARGS="--require-unchanged" > verification.json
```

The report covers keys, exclusions, target counts, signature fields, approved signer and CLA Group pairs, sanctions flags, managers, company links and all six active approval lists. It also checks LF usernames against the stored decisions, profiles, provider IDs and logins, email addresses and LF flags, CLA switches, project assignments, repository groups and enforcement flags. It uses the recorded account checks without calling the directory. Only counts appear in the comparison results. Look up individual exceptions in the restricted database. Omit `--require-unchanged` for the first load. The flag requires an incremental replay with zero service-row changes.

The `projects` pass also reads `projects-cla-groups`. A group without a foundation takes the single distinct foundation from its links. Only groups without either source fall back to `project_external_id`. Review `conflicting CLA Group foundations` before the switch. An explicit group value wins. If the links disagree and the group has no value, the importer leaves it unset.

To check PDF presence, add `--document-keys=/path/to/transferred-keys.txt` to `ARGS`. Include the signed PDFs and CLA Group documents from the destination inventory, one object key per line. Include extensionless keys. Older storage documents use the file ID when the URL is absent. Cross-stage URLs are never followed. Review missing keys against the legacy inventory before the switch. Without it, `document_inventory_checked` is false and only the stored key is checked. Acknowledgements have no PDF. Confirm transfer and resolve differences before cutover.

For a separate count of unresolved DocuSign cases, pass `--envelope-review=/private/review.json` to `verify`. Refresh the file from the provider before the switch. Keep it outside the repository. The command checks the supplied records against the imported signatures in the same read-only transaction. It never contacts DocuSign or changes an approval.

```json
{
  "stage": "dev",
  "checked_at": "2026-01-01T12:00:00Z",
  "records": [
    {
      "signature_id": "00000000-0000-4000-8000-000000000001",
      "kind": "ccla",
      "envelope_id": "00000000-0000-4000-8000-000000000002",
      "status": "voided",
      "approved": true
    }
  ]
}
```

Include one row per signature. Use `icla` or `ccla` and the observed `voided`, `sent`, `delivered` or `declined` status. Multiple signatures can reference the same envelope. Invalid inputs, duplicate signatures, conflicting statuses, missing agreements and changed IDs or approvals fail verification. The `envelope_review` section reports the observation time, expected and matched counts, and approved and total rows by kind and status. Without this file the section is omitted. A successful comparison still leaves the decision about these agreements to the owner.

Check the final JSON log entry and the latest complete report. Each pass counts accepted source rows, exclusions and warnings separately from actual inserted, updated and deleted rows in each destination. A source may write multiple children. The two signature passes account for the opposite kind as `other_pass`. Replaying unchanged data should give zero service-table mutations. Run history and diagnostics still advance.

```sql
SELECT status, started_on, finished_on, jsonb_pretty(report)
FROM easycla.import_runs ORDER BY started_on DESC LIMIT 1;

SELECT source_table, warning, reason, count(*)
FROM easycla.import_quarantine
GROUP BY source_table, warning, reason ORDER BY 1, 2, 3;
```

Warnings describe optional data that could not be carried over. Exclusions have a source ID and reason, including unsigned rows and duplicate winners. Inspect details only in the restricted database. A signature added or changed after selection is reported separately. Rerun after writes stop and resolve all such rows before switching. A full pass clears old issues for that pass. A clean run records the new writes separately from its initial truncation.

## Passes

| Pass | Source table | Writes |
|---|---|---|
| `projects` | `projects` | `cla_groups`, `cla_group_documents` (id = `uuid5` of group, type, version, creation date) |
| `projects-cla-groups` | `projects-cla-groups` | `cla_group_projects` (id = `uuid5` of the legacy project id) |
| `users` | `users` | `users`, `user_identities`, `user_emails` |
| `companies` | `companies` | `signing_entities` (`b2b_org_uid` only for an Account confirmed by member-service) |
| `signatures:ccla` | `signatures` (type `ccla`, signed) | `cclas`, `ccla_managers` (from `signature_acl`), the approval lists inside the row as active `approval_list_entries` |
| `approvals` | `approvals` | `approval_list_entries` (own id and dates, active only when the CCLA's list carries the value) |
| `signatures:user` | `signatures` (types `cla`, `ecla`, signed) | `signatures` (`icla`, or `acknowledgement` under the company's approved CCLA) |
| `cla-manager-requests` | `cla-manager-requests` | `ccla_manager_requests` |
| `repositories` | `repositories` | `repositories` |
| `github-orgs` | `github-orgs` | `github_organizations` (id = `uuid5` of the name in lower case) |
| `gitlab-orgs` | `gitlab-orgs` | `gitlab_groups` (the OAuth token is not imported) |
| `gerrit-instances` | `gerrit-instances` | `gerrit_instances` |
| `events` | `events` | `activity_events` (legacy ids in `legacy`) |

## Selection and cutover

The [inventory](../docs/rewrite/03-data-inventory.md) and [mapping](../docs/rewrite/04-data-design.md) describe the source quirks and decisions.

- The importer reads narrow projections first. It keeps referenced users and checks stored LF usernames with `lfx.auth-service.user_account.read`. A verified email or a matching GitHub login backed by a source account ID must agree. Auth-service returns the linked GitHub handle only. The numeric ID comes from the source and stays unproven. The importer never searches by email. Verified duplicates merge into the oldest user. The ICLA PDF key uses the original user ID. Acknowledgements have no signed PDF. Imported identities remain unproven. Managers and requesters require an exact LF account.
- A CCLA with an approval list wins over one without, then the later signing wins. The CCLA lists control active approvals, including GitLab usernames and groups. The oldest matching active entry supplies the source ID and dates. Removed entries stay historical. A contributor's own acknowledgement wins over an automatic one, then the oldest wins. Stable IDs break ties.
- If a CCLA had a nonempty manager list and no LF account was confirmed, the importer sets `cclas.first_manager_requires_support`. The first-manager route must return 409 and direct the caller to support. An empty list or a confirmed manager clears the flag on replay.
- The importer checks Salesforce Account IDs with `lfx.member.b2b_org_lookup` at up to four requests per second. It keeps the legacy ID, company, CCLAs and signatures even when no organization matches. Each unlinked company gets a warning. A service error stops the run.
- Project SFIDs resolve through `lfx.lookup_v1_mapping` and `lfx.projects-api.get_slug`. Missing mappings keep the legacy ID and produce a warning. A lookup failure stops the job. The GitLab OAuth field is excluded from scans. The raw DocuSign answer supplies the envelope ID and completed-status check and is discarded.

## Run the one-off Job

The import workflow tests PRs against PostgreSQL 17 and publishes the image on pushes to `main`. The optional Helm Job is disabled by default. It requires the `easycla-backend` namespace, `lfx-easycla-backend` service account with IRSA, the `lfx-easycla-backend-secrets` ExternalSecret target and image pull access. Its migration init container uses the RDS host, port, dbname, username and password. Only the DynamoDB client assumes the legacy reader role. IRSA's `AWS_ROLE_ARN` stays unchanged.

Use a unique release name for each run. Check the cluster, reader role, NATS endpoint and database belong to the same stage. Supply the published image digest and the stage's reader ARN. Rehearse on dev first.

```sh
helm install "$RELEASE" charts/easycla-import --kube-context lfx-dev -n easycla-backend \
  --set enabled=true --set-string image.digest="$DIGEST" --set-string readerRoleArn="$READER_ARN"
kubectl --context lfx-dev -n easycla-backend logs -f "job/$RELEASE-import" -c import
kubectl --context lfx-dev -n easycla-backend wait --for=condition=complete --timeout=4h "job/$RELEASE-import"
```

For the comparison after replay, install a fresh release with `--set mode=verify` and read logs from `-c verify`. This runs `/app/verify --require-unchanged` without migrations or directory access. Check the PDF inventory separately.

The chart supports `stage=dev` (4 hour deadline) and `stage=prod` (24 hours). Use `mode=prepare-users,userCheckHours=24` for prechecks. Only `mode=clean` truncates data. The default `mode=import` resumes and upserts. Set `userCheckHours` explicitly on each Job that can reuse signer checks and `onDemandReadUnits` to adjust the scan pace. The chart installs no scheduled Jobs. Do not include an enabled Job in continuous deployment.

Keep publication disabled until the platform team agrees on the rate. [#7658](https://github.com/linuxfoundation/lfx-self-serve/issues/7658) owns reconciliation checks and [#7659](https://github.com/linuxfoundation/lfx-self-serve/issues/7659) owns PDF transfer. The service reconcile worker must publish through its throttled outbox. The switch must set `easycla.import_control.cutover_on` on its single row **before** enabling service writes, then remove the cross-account grants. The importer checks this marker before starting and in each write transaction.

## Tests

`make test` runs the race-enabled Go suite. Set `TEST_DATABASE_DSN` to a disposable, empty database named `easycla_test` to include migrations, writes, interruption, replay and cutover checks. The integration test removes its own schema when it finishes.
