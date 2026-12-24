<!-- Copyright The Linux Foundation and each contributor to LFX. -->
<!-- SPDX-License-Identifier: MIT -->

# EasyCLA rewrite — 02: Authorization model

Status: first draft, for the EasyCLA team. It goes to the architects with the architecture document.
Related: [01-route-list.md](./01-route-list.md) (which route checks which relation), [fga/model.fga](./fga/model.fga) and [fga/tests.yaml](./fga/tests.yaml) (the model below, runnable)

## Principles

1. **The gateway decides.** The service makes no permission decision. Every guarded route names one object and checks one relation on it.
2. **Postgres is the source of truth.** Every relation below is derived from a row. The service publishes each change through its outbox, removals included, so OpenFGA follows Postgres after a short delay. A reconcile job publishes the current state again and removes what is left over.
3. **Three new types, no more.** A type exists only where single objects need their own permissions. Everything else belongs to one of the three and is checked on it.
4. **Project roles are the platform's.** EasyCLA reads the project's Manage and View roles. The only role EasyCLA adds on the project side is the CLA Maintainer.
5. **A contributor needs no role.** Contributors act for themselves through the caller's own routes under `/cla/me`. The identity comes from the token, never from the request. These routes hold only the caller's own profile and activity.

## The model

```
type cla_group
  relations
    define project: [project]
    define writer: writer_guard from project
    define maintainer: [user] or writer
    define auditor: maintainer or auditor_guard from project

type ccla
  relations
    define cla_group: [cla_group]
    define b2b_org: [b2b_org]
    define manager: [user]
    define auditor: manager or cla_manager from b2b_org or auditor from b2b_org or auditor from cla_group
    define first_manager_guard: writer from b2b_org

type cla_signature
  relations
    define cla_group: [cla_group]
    define ccla: [ccla]
    define signer: [user]
    define writer: maintainer from cla_group or manager from ccla
    define auditor: signer or writer or auditor from cla_group or auditor from ccla
```

Three relations are added to the existing `b2b_org` type, following the architect's direction of 2026-10-29:

```
    define ccla: [ccla]
    define cla_manager: manager from ccla
    define nav_guard: auditor or cla_manager
```

| Type | What it is | Relation | Who holds it | What it allows |
|---|---|---|---|---|
| `cla_group` | A CLA Group | `writer` | People who manage any project of the group | Edit the group, its template and its projects |
| | | `maintainer` | The group's CLA Maintainers, and its writers | Repositories, invalidate an ICLA, add and remove CLA Maintainers, notification switches |
| | | `auditor` | People who can view any project of the group, and everyone above | Read the group's repositories, signatures and activity |
| `ccla` | One signed corporate CLA: of one signing entity of a company, for one CLA Group (see open question 9) | `manager` | The CLA Managers of this CCLA | CLA Managers, approval list, settings |
| | | `auditor` | Its managers, the CLA Managers of the company's other CCLAs, the people who can view the company, and the auditors of its CLA Group | Read the CCLA, its managers, approval list and activity |
| | | `first_manager_guard` | The people who can edit the company | Name the first CLA Manager of a CCLA that has none. Nothing else |
| `cla_signature` | An ICLA, or an employee's acknowledgement under a CCLA | `signer` | The person who signed | Message the company's CLA Managers |
| | | `writer` | ICLA: the group's maintainers. Acknowledgement: the CCLA's managers | Invalidate it |
| | | `auditor` | The signer, and the auditors of its CLA Group or CCLA | Read it and download the signed PDF |
| `b2b_org` | A company (existing type) | `nav_guard` | The company's auditors and its CLA Managers | Open the Company Lens. Checked by the UI only |

A CLA Maintainer is granted on one `cla_group` object, so the role never reaches another group, also not the group of a sub-project.

An ICLA carries only `cla_group` and an acknowledgement carries only `ccla`. That keeps the two sides apart: CLA Maintainers invalidate ICLAs, CLA Managers invalidate their employees' acknowledgements.

Not in the model, on purpose:

- **Repositories, CLA Managers, CLA Maintainers, approval lists, templates, activity.** They live inside a CLA Group or a CCLA and are checked on it.
- **Companies.** A company is the platform's `b2b_org`. EasyCLA keeps no company object of its own.
- **`viewer`.** What a CLA Group shows to everyone (name, CLA types, documents) is public, so those routes need no check.

## Who creates what

| Object | Created by |
|---|---|
| `cla_group` | A caller with `writer_guard` on the project named in the request |
| `ccla` | The service, when DocuSign confirms the signature. Any signed-in user can start a CCLA for a company with a signing request (`/cla/me/signing_requests`), as today. The request is not an object in the model and gives no permission on anything |
| `cla_signature` | The service, when DocuSign confirms a contributor's ICLA, or when a contributor acknowledges. Both start with a signing request |

## Today's roles

| Today (ACS role) | In the new model |
|---|---|
| Program roles: `project-manager`, `community-program-manager`, `lf-program-manager`, `cla-program-manager`, `formation-team` | Manage role on the project, so `writer` on its CLA Group |
| `lf-executive`, `lf-admin`, `lf-operations` | The platform's staff teams on the project: Manage gives `writer`, View gives `auditor` |
| `admin` | Manage role on the project, so `writer` |
| `viewer` | View role on the project, so `auditor` |
| `cla-manager`, for a company and a project | `manager` on the company's `ccla` for that CLA Group |
| `cla-manager-designee` | No relation. It is the person who started a CCLA request |
| `cla-signatory` | No relation. The signatory signs in DocuSign |
| `company-admin`, `contact` | Not EasyCLA's. They are roles on the company, held in `b2b_org`. As today, people who can view the company read its CCLAs, and people who can edit it can name the first CLA Manager of a CCLA that has none |
| Any signed-in user, as a contributor | No relation. The `/cla/me` routes |
| The Gerrit login check (a machine client) | `member` of the team `cla_authorization_readers` |
| New: CLA Maintainer | `maintainer` on one `cla_group` |

Differences from today, for the product owner to sign off:

- **`admin` gains** repository management and ICLA invalidation, because it becomes Manage.
- **The LF staff roles gain** ICLA invalidation where they hold Manage.
- **A CLA Manager's scope** becomes one CLA Group. Today it is one company and one project.
- **A company's CLA data** is read only by people with a relation to that CCLA, to its company or to its CLA Group.
- **Signing entities.** A CLA Manager can read the CCLAs of the other signing entities of the same company. Today the list of CLA Managers is per signing entity (see open question 9).

## What the service publishes

| Row in Postgres | Relation published |
|---|---|
| A project of a CLA Group (the foundation and each enrolled project) | `project` on `cla_group` |
| A CLA Maintainer | `maintainer` on `cla_group` |
| A signed CCLA | `cla_group` and `b2b_org` on `ccla`, and `ccla` on the company's `b2b_org` |
| A CLA Manager | `manager` on `ccla` |
| A signed ICLA | `cla_group` and `signer` on `cla_signature` |
| An acknowledgement | `ccla` and `signer` on `cla_signature` |

The Gerrit check's client is added to its team by the platform's team tooling, not by the service.

## Rules outside the model

These routes have no object to check. The service enforces the rule itself, and each one is listed in the route list.

- **`/cla/me` routes.** Any signed-in user, acting only for themself.
- **Webhooks from GitHub, GitLab and DocuSign.** Public. The service verifies each call.
- **Links from a pull request, a merge request or Gerrit.** They open the signing page in Self Serve and are not routes of the service.

## Open questions

| # | Question | Proposal | Who decides |
|---|---|---|---|
| 1 | Imported signatures mostly have no LF username, so they get no `signer` | Set it at import where the user record has a username or the auth service finds one. Set the rest when the person next proves the GitHub or GitLab account at `/cla/me/identities` | Architects, EasyCLA team |
| 2 | The `ccla` link on `b2b_org` is written by EasyCLA onto a type the member service owns | Follow the architect's direction. How it is published is open | Architects |
| 3 | A CCLA whose CLA Managers have all left the company. They are still on its list, so nobody can name a first one | As today: not solved in the product, a support request. A staff action for it is tracked in linuxfoundation/lfx-self-serve#7074. A CCLA with an empty list is solved: people who can edit the company name the first CLA Manager | Product owner |
| 4 | CSV and PDF exports are for LF staff in M4. The CLA Maintainer prototype shows them too | `auditor` on the group and membership of the LF staff team, until decided | Product owner |
| 5 | "Only LF staff create a CLA Group" is a screen rule in M4 | Make it a real check: `writer_guard` on the project and membership of the LF staff team | Product owner |
| 6 | A company that is not a `b2b_org` yet | Its `ccla` works without the company link. Its managers cannot open the Company Lens | EasyCLA team |
| 7 | Signature records in the search index hold names and e-mail addresses | Index them, readable by `auditor` only | Architects |
| 8 | Type name `ccla` has no product prefix, unlike `cla_group` and `cla_signature` | Keep `ccla`, the architect's own name for it | Architects |
| 9 | Signing entities. Today one Account can hold several company records, each with its own name, its own CCLA for the same CLA Group, its own CLA Managers and its own approval list (3,821 records for 3,354 Accounts in production). Is a `ccla` one signed agreement of one signing entity? Where does the signing entity name live once the company is only a `b2b_org`? May `cla_manager from b2b_org` read the CCLAs of the other signing entities of the Account? | Yes, one `ccla` per signing entity and CLA Group, each with its own managers and approval list. The name is EasyCLA's own data, kept with the CCLA ([04](./04-data-design.md), open point 1). Reading across signing entities: allow it, read-only, as one more difference for the product owner to sign off. The other way is to drop `cla_manager from b2b_org` from `auditor`, so that a CLA Manager sees only the CCLAs they manage | Product owner, architects |
| 10 | The relation names `manager` and `maintainer` are names of positions. The platform prefers names that are not tied to a position | Keep them until the architects decide: `manager` is the name in the architect's direction of 2026-10-29 | Architects |

## Running the model

```bash
cd docs/rewrite/fga
fga model test --tests tests.yaml
```

Without the CLI installed: `docker run --rm -v "$PWD:/work" -w /work openfga/cli model test --tests tests.yaml`.
