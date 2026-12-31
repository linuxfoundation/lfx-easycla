<!-- Copyright The Linux Foundation and each contributor to LFX. -->
<!-- SPDX-License-Identifier: MIT -->

# EasyCLA rewrite — 02: Authorization model

Status: first draft, for the EasyCLA team. It goes to the architects with the architecture document.
Related: [01-route-list.md](./01-route-list.md) (which route checks which relation), [fga/model.fga](./fga/model.fga) and [fga/tests.yaml](./fga/tests.yaml) (the model below, runnable)

## Principles

1. **The gateway decides.** The service makes no permission decision. Every guarded route names one object and checks one relation on it. A route that needs a second condition has a second check at the gateway: LF staff is `member` on the platform team `team:lf-staff`.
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
    define company_auditor: manager or first_manager_guard or auditor from b2b_org
    define auditor: company_auditor or auditor from cla_group
    define first_manager_guard: writer from b2b_org

type cla_signature
  relations
    define cla_group: [cla_group]
    define ccla: [ccla]
    define signer: [user]
    define writer: maintainer from cla_group or manager from ccla
    define auditor: signer or writer or auditor from cla_group or auditor from ccla
```

Nothing is added to the existing `b2b_org` type, and the service writes no tuple on it. A CLA Manager holds a role on one CCLA, not on the company. The architect's direction of 2026-10-29 links a `b2b_org` to its CCLAs, so that a CLA Manager also reads the company's other CCLAs and a navigation relation opens the Company Lens. That link needs two platform changes, and it can be added after M5 without changing a route. Until then Self Serve finds a CLA Manager's companies from the CCLAs the person manages, through the query service.

| Type | What it is | Relation | Who holds it | What it allows |
|---|---|---|---|---|
| `cla_group` | A CLA Group | `writer` | People who manage any project of the group | Edit the group, its template and its projects |
| | | `maintainer` | The group's CLA Maintainers, and its writers | Repositories, invalidate an ICLA, add and remove CLA Maintainers, notification switches |
| | | `auditor` | People who can view any project of the group, and everyone above | Read the group's repositories, signatures and activity |
| `ccla` | One signed corporate CLA: of one signing entity of a company, for one CLA Group (see open question 9) | `manager` | The CLA Managers of this CCLA | CLA Managers, approval list, settings |
| | | `company_auditor` | Its managers, and the people who can view or edit the company | Download the signed CCLA |
| | | `auditor` | The company side above, and the auditors of its CLA Group | Read the CCLA, its managers, approval list and activity |
| | | `first_manager_guard` | The people who can edit the company | Name the first CLA Manager of a CCLA that has none. It is also part of `auditor`, so the same people read the CCLA |
| `cla_signature` | An ICLA, or an employee's acknowledgement under a CCLA | `signer` | The person who signed | Message the company's CLA Managers; download their own signed ICLA |
| | | `writer` | ICLA: the group's maintainers. Acknowledgement: the CCLA's managers | Invalidate it |
| | | `auditor` | The signer, and the auditors of its CLA Group or CCLA | Read it |

A CLA Maintainer is granted on one `cla_group` object, so the role never reaches another group, also not the group of a sub-project.

An ICLA carries only `cla_group` and an acknowledgement carries only `ccla`. That keeps the two sides apart: CLA Maintainers invalidate ICLAs, CLA Managers invalidate their employees' acknowledgements.

Not in the model, on purpose:

- **Repositories, CLA Managers, CLA Maintainers, approval lists, templates, activity.** They live inside a CLA Group or a CCLA and are checked on it.
- **Connected GitHub organizations and GitLab groups.** One belongs to a foundation and serves every CLA Group of it, while each repository is in one CLA Group. So enabling a repository is checked on its CLA Group, and connecting, changing or removing the organization on the foundation's `project` (open question 11).
- **Companies.** A company is the platform's `b2b_org`. EasyCLA keeps no company object of its own.
- **`viewer`.** What a CLA Group shows to everyone (name, CLA types, documents) is public, so those routes need no check.

## Who creates what

| Object | Created by |
|---|---|
| `cla_group` | A caller with `writer_guard` on the project named in the request, who is LF staff (`member` on `team:lf-staff`) |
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
| `cla-manager-designee` | No relation. It is the person who started a CCLA signing request. Starting one needs only an LF login |
| `lf-staff` | Membership of `team:lf-staff`, a second check at the gateway on the routes that are for LF staff only |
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
- **A CLA Manager reads only the CCLAs they manage.** Today a CLA Manager also sees the company's other CCLAs, read-only. People with a role on the company still read all of them, for every signing entity (see open question 9).
- **The company side.** The people who can view or edit a company are whoever holds `auditor` or `writer` on its `b2b_org` in the platform's model. That reaches across the company's parent and child organizations, and it includes membership key contacts and the staff teams that hold a role on organizations. The product owner confirms that these people may read a company's CCLAs and approval lists.
- **My CLAs.** An imported signature that carries a GitHub or GitLab account shows for a person only after they have proven that account. Today a matching e-mail address is enough (see open question 1).
- **No designee role.** The person who starts a CCLA becomes its first CLA Manager when it is signed. Naming another person before the CCLA is signed is not carried over.
- **Organizations and groups of a foundation.** A role on a child project does not connect, change or remove them. Today the Project Lens accepts a child project.

## What the service publishes

| Row in Postgres | Relation published |
|---|---|
| A project of a CLA Group (the foundation and each enrolled project) | `project` on `cla_group` |
| A CLA Maintainer | `maintainer` on `cla_group` |
| A signed CCLA | `cla_group` and `b2b_org` on `ccla` |
| A CLA Manager | `manager` on `ccla` |
| A signed ICLA | `cla_group` and `signer` on `cla_signature` |
| An acknowledgement | `ccla` and `signer` on `cla_signature` |

The Gerrit check's client is added to its team by the platform's team tooling, not by the service.

## Rules outside the model

These routes have no relation to check. The service enforces the rule itself, and each one is listed in the route list.

- **`/cla/me` routes.** Any signed-in user, acting only for themself.
- **The template catalogue.** Any signed-in user reads the standard templates and previews one.
- **Requests to the CLA Managers of a CCLA.** Any signed-in user can ask to become a CLA Manager or to be approved. The request records the caller and gives no permission.
- **Impersonated sessions.** Read-only. No write is accepted when LF staff view Self Serve as another user.
- **Webhooks from GitHub, GitLab and DocuSign.** Public. The service verifies each call.
- **Links from a pull request, a merge request or Gerrit.** They open the signing page in Self Serve and are not routes of the service.

## Open questions

| # | Question | Proposal | Who decides |
|---|---|---|---|
| 1 | Imported signatures mostly have no LF username, so they get no `signer` | Set it at import only where the stored username is confirmed at the auth service ([03](./03-data-inventory.md), open point 6). The rest is set on the person's `PUT /cla/me`: for a record that carries one of the caller's proven GitHub or GitLab accounts, and by a verified e-mail address only for a record that has no account | Architects, EasyCLA team |
| 2 | The `ccla` link on `b2b_org` | Not in M5: nothing is added to `b2b_org`. Whether Self Serve may find a CLA Manager's companies from the person's direct grants, in place of a navigation relation on `b2b_org`, is for the architects | Architects |
| 3 | A CCLA whose CLA Managers have all left the company. They are still on its list, so nobody can name a first one | As today: not solved in the product, a support request. A staff action for it is tracked in linuxfoundation/lfx-self-serve#7074. A CCLA with an empty list is solved: people who can edit the company name the first CLA Manager | Product owner |
| 4 | CSV and PDF exports are for LF staff in M4. The CLA Maintainer prototype shows them too | `auditor` on the group and `member` on `team:lf-staff`, until decided. A single signed PDF on the project side keeps that limit too (open point 8 in [01](./01-route-list.md)) | Product owner |
| 5 | Only LF staff create a CLA Group | `writer_guard` on the project and `member` on `team:lf-staff`, both checked at the gateway | Product owner |
| 6 | A company that is not a `b2b_org` | A new CCLA is always signed for a `b2b_org`. An imported CCLA of a company the platform does not know keeps deciding pull request checks, without the company link. Its CLA Managers reach it through the list of the CCLAs they manage | EasyCLA team |
| 7 | Signature records in the search index hold names and e-mail addresses | Index them, readable by `auditor` only | Architects |
| 8 | Type name `ccla` has no product prefix, unlike `cla_group` and `cla_signature` | Keep `ccla`, the architect's own name for it | Architects |
| 9 | Signing entities. Today one Account can hold several company records, each with its own name, its own CCLA for the same CLA Group, its own CLA Managers and its own approval list (3,821 records for 3,354 Accounts in production). Is a `ccla` one signed agreement of one signing entity? Where does the signing entity name live once the company is only a `b2b_org`? May a CLA Manager read the CCLAs of the other signing entities of the Account? | Yes, one `ccla` per signing entity and CLA Group, each with its own managers and approval list. The name is EasyCLA's own data, kept with the CCLA ([04](./04-data-design.md), open point 1). A CLA Manager sees only the CCLAs they manage. People with a role on the company read the CCLAs of all its signing entities | Product owner, architects |
| 10 | The relation names `manager` and `maintainer` are names of positions. The platform prefers names that are not tied to a position | Keep them until the architects decide: `manager` is the name in the architect's direction of 2026-10-29 | Architects |
| 11 | A connected GitHub organization or GitLab group serves every CLA Group of its foundation: 4 organizations have enabled repositories in several CLA Groups today, one of them in 13 | Guard connecting, changing and removing it by `writer_guard` on the foundation's `project`, as for creating a CLA Group, with no new type. Enabling a repository stays on its CLA Group | Architects |

## Running the model

```bash
cd docs/rewrite/fga
fga model test --tests tests.yaml
```

Without the CLI installed: `docker run --rm -v "$PWD:/work" -w /work openfga/cli model test --tests tests.yaml`.
