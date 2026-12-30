<!-- Copyright The Linux Foundation and each contributor to LFX. -->
<!-- SPDX-License-Identifier: MIT -->

# LFX EasyCLA

EasyCLA on the LFX v2 platform: a Go service on Postgres behind the LFX API gateway. It replaces today's EasyCLA API and database ([linuxfoundation/easycla](https://github.com/linuxfoundation/easycla)).

The work is tracked in the epic [lfx-self-serve#7354](https://github.com/linuxfoundation/lfx-self-serve/issues/7354).

## Design

| Document | What it holds |
|---|---|
| [Route list](rewrite/01-route-list.md) | The routes of the new service and the routes of today's API that each one replaces |
| [Authorization model](rewrite/02-authorization-model.md) | The OpenFGA types and relations, and how today's roles map to them |
| [Data inventory](rewrite/03-data-inventory.md) | Today's DynamoDB tables as they are in production, and what an import has to handle |
| [Data design](rewrite/04-data-design.md) | The Postgres schema and the field mapping from today's tables |
