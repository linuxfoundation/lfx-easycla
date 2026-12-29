<!-- Copyright The Linux Foundation and each contributor to LFX. -->
<!-- SPDX-License-Identifier: MIT -->

# EasyCLA backend

Go module `github.com/linuxfoundation/lfx-easycla/backend`: the schema (`db/migrations`), the migration runner (`cmd/migrate`) and the import from today's EasyCLA (`cmd/import`).

## Import from today's EasyCLA

`cmd/import` reads the `cla-<stage>-*` DynamoDB tables (scan only, nothing is ever written there) and upserts the rows into the `easycla` schema by their ids, so it can run at any time:

- an interrupted table continues from its checkpoint (`import_checkpoints`);
- a finished table is scanned again on the next run and refreshed in place;
- `--clean` empties every table of the schema first and imports everything again;
- `--dry-run` reads and converts without a write; `--limit N` stops each table after N rows;
- a row the schema cannot take is recorded in `import_quarantine` by id and reason.

Configuration is the environment only: `DATABASE_DSN` (or `DB_*`), `EASYCLA_STAGE`, and the standard AWS variables. `import.env.example` lists them; a filled copy goes to `import.env.secret`, which git ignores.

```
make migrate
make import ARGS="--tables projects,projects-cla-groups,users --limit 200"
make import-clean
```

Tables in this version: `projects` (CLA Groups and their documents), `projects-cla-groups`, `users` (users, their GitHub and GitLab accounts, e-mail addresses). The mapping of every attribute is in [docs/rewrite/04-data-design.md](../docs/rewrite/04-data-design.md); the remaining tables, the v2 project uid lookup and the auth-service check of usernames follow.
