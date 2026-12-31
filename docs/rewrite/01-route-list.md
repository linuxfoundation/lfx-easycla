<!-- Copyright The Linux Foundation and each contributor to LFX. -->
<!-- SPDX-License-Identifier: MIT -->

# EasyCLA rewrite — 01: Route list

Status: first draft, for the EasyCLA team. Once agreed, every change to today's API is also made here.
Related: [02-authorization-model.md](./02-authorization-model.md) (the types and relations named below)

The routes of the new service, and the routes of today's API that each one replaces. It is built from what today's callers need, not from the old API: the Self Serve server, the contributor flow, GitHub, GitLab, DocuSign and the Gerrit login check. The used routes of each caller are in the [usage snapshot of 2026-12-16](https://github.com/linuxfoundation/easycla/pull/5382).

## How to read it

- **Paths of objects** are not under a service prefix. Each of the three object types has its own root path on the LFX API gateway, named after the type as on the other LFX services: `/cla_groups`, `/cclas` and `/cla_signatures`.
- **Paths under `/cla`** are only for routes that act on no object: webhooks, the Gerrit login check, the template catalogue and the caller's own routes.
- **Routes of a foundation** are guarded by a relation on its `project`, so they are under the project's path, `/projects/{project_uid}/`, with names that start with `cla_`. The EasyCLA service serves them: its route at the gateway matches exactly these paths, and every other path under `/projects/` stays with the project service.
- **Nothing a browser opens is a route of the service.** Links, the page after the GitHub App is installed and every GitHub or GitLab login redirect end in Self Serve.
- **Ids.** A CLA Group, a CCLA and a signature keep the ids they have today. A project is named by its v2 project uid and a company by its `b2b_org` uid. No route takes a Salesforce project id.
- **One route per action**, on the object it acts on.
- **Updates follow the platform's update policy.** A `PUT` on a resource replaces the whole of it: its `GET` returns an ETag, and the `PUT` needs it in `If-Match` (412 when it is stale, 428 when it is missing). A `PUT` or `DELETE` that names one member of a set in its path (a project, a repository, a CLA Manager, a CLA Maintainer) and `PUT /cla/me` are idempotent actions and need no `If-Match`.
- **A child belongs to the object in the path.** Where a path names something below the checked object (a repository, a manager request, an organization of a foundation), the service checks that it belongs to that object and answers 404 when it does not. A signing request is returned only to its own caller.
- **Lists come from the query service**, which shows a caller only the records they may see. The service offers single objects, the short lists that live inside one object, and activity (open point 4).
- **No write in an impersonated session.** When LF staff view Self Serve as another user, reads run as that user and no write is accepted. How it is refused is in the architecture document.
- **Refusals** that a client must tell apart, such as a sanctioned company, have a stable code in the error body. The codes are fixed before Self Serve builds against them.
- **Check** is what the gateway checks before the call reaches the service:

| Check | Meaning |
|---|---|
| public | No token needed |
| signed in | Any signed-in user. The service acts only for the caller |
| a relation | The caller must hold it on the object in the path |
| a relation, and LF staff | Two checks at the gateway: the relation, then `member` on `team:lf-staff` |

## Public and machine routes

| Route | Replaces | Check | The service must also |
|---|---|---|---|
| `POST /cla/webhooks/github` | `POST /v2/github/activity`, `POST /v4/github/activity` | public | Verify GitHub's signature. Store the event, answer, then work |
| `POST /cla/webhooks/gitlab` | `POST /v4/gitlab/activity` | public | Verify the hook's secret |
| `POST /cla/webhooks/docusign` | The five `POST /v4/signed/...` callbacks | public | Confirm the envelope with DocuSign before changing a signature |
| `GET /cla/authorizations/{cla_group_uid}/{username}` | `GET /v4/cla/authorization` | `member` on `team:cla_authorization_readers` | Machine route for the Gerrit login check |

The three webhooks are the only public routes of the service that change anything. Health probes are not routed through the gateway.

## The caller's own routes

All are **signed in**, with no object to check. The service takes the identity from the token and never from the request. They read and write only the caller's own records: the profile, the signing requests and the caller's own acknowledgement. No route here changes a CLA Group, a CCLA or another person's signature. The status route returns one fact about other objects: which signing entities of a company have a signed CCLA for a CLA Group.

| Route | Replaces | What it does |
|---|---|---|
| `GET`, `PUT /cla/me` | `GET /v2/user/{user_id}`, `GET /v4/user-from-token`, `POST` and `PUT /v3/users` | The caller's own contributor record: linked GitHub and GitLab accounts, e-mail addresses. `GET` only reads. `PUT` creates the record when there is none and attaches the caller's imported records to it. It is a write, so it never runs in an impersonated session |
| `POST /cla/me/identities/{provider}` | `GET /v2/user-from-session`, `GET /v4/gitlab/user/oauth/callback` | Takes the one-time code of a GitHub or GitLab login. Self Serve receives the redirect and checks the state it issued. The service exchanges the code itself and never accepts an account id |
| `GET /cla/me/status/{cla_group_uid}` | `GET /v2/user/{user_id}/active-signature`, `GET /v2/user/{user_id}/project/{project_id}/last-signature`, `POST /v2/check-prepare-employee-signature`, `GET /v3/company/{companyID}/cla-group/{claGroupID}/org-lens`, `GET .../is-cla-manager-designee`, `GET /v3/company/signing-entity-name` | What the caller still needs for this CLA Group: an ICLA, an approval by the company, an acknowledgement. For the company the caller picks, it names the signing entities that have a signed CCLA for this CLA Group, so the contributor finds the right one without a lookup by name |
| `POST /cla/me/signing_requests`, `GET /cla/me/signing_requests/{uid}` | `POST /v4/request-individual-signature`, `POST /v4/self-serve/prepare-sign`, `POST /v2/request-employee-signature`, `POST /v1/user/gerrit`, `POST /v4/self-serve/request-corporate-signature`, the two `.../cla-manager-designee` routes, `POST /v4/user/{userID}/invite-company-admin` | Starts an ICLA, an acknowledgement, or a CCLA for a company (sign it, or send it to a signatory). Uses the open envelope again, and creates none for someone who has signed. The signature or the CCLA exists only when signing is confirmed. An acknowledgement needs no DocuSign and is recorded at once |

## CLA Group routes

The check is on `cla_group:{uid}`.

| Route | Replaces | Check | The service must also |
|---|---|---|---|
| `GET /cla_groups/{uid}` | `GET /v2/project/{project_id}`, `GET /v4/cla-group/{claGroupID}/catalogue` | public | Return the group's own fields, which are all public: its name and description, the CLA types it offers with their switches, and its projects. They are also everything that `PUT /cla_groups/{uid}` replaces, so this read carries the ETag |
| `GET /cla_groups/{uid}/documents/{type}` | `GET /v4/template/{claGroupID}/preview` | public | The ICLA or CCLA text as a PDF |
| `POST /cla_groups` | `POST /v4/cla-group`, `POST /v4/cla-group/validate` | `writer_guard` on the `project` named in the request, and LF staff | Answer with the validation errors, so no separate validate route |
| `PUT /cla_groups/{uid}` | `PUT /v4/cla-group/{claGroupID}` | `writer` | |
| `POST /cla_groups/{uid}/documents` | `POST /v4/clagroup/{claGroupID}/template` | `writer` | Create a new version of the group's CLA documents from a template |
| `PUT`, `DELETE /cla_groups/{uid}/projects/{project_uid}` | `PUT .../enroll-projects`, `PUT .../unenroll-projects` | `writer` | Check that the project is under the group's foundation and in no other CLA Group |
| `GET /cla_groups/{uid}/maintainers` | New | `auditor` | |
| `PUT`, `DELETE /cla_groups/{uid}/maintainers/{username}` | New | `maintainer` | By exact LF username. Say in the answer of the `PUT` whether the account was found, and limit attempts per caller. No lookup route before it |
| `GET`, `PUT /cla_groups/{uid}/notifications` | New | `auditor`, `maintainer` | |
| `GET /cla_groups/{uid}/repositories` | `GET /v4/project/{projectSFID}/github/organizations`, `.../github/repositories`, `.../gitlab/organizations`, `.../gitlab/repositories`, `GET .../gerrits` | `auditor` | GitHub organizations, GitLab groups and Gerrit instances with their repositories |
| `PUT`, `DELETE /cla_groups/{uid}/github_repositories/{repository_id}` | `POST`, `DELETE /v4/project/{projectSFID}/github/repositories...` | `maintainer` | Enforce one repository, or stop |
| `PUT`, `DELETE /cla_groups/{uid}/gitlab_repositories/{repository_id}` | `PUT /v4/project/{projectSFID}/gitlab/repositories` | `maintainer` | As for GitHub: one repository per call |
| `DELETE /cla_groups/{uid}/gerrit_instances/{gerrit_uid}` | `DELETE .../gerrits/{gerritID}` | `maintainer` | |
| `GET /cla_groups/{uid}/activity` | `GET /v4/events/project/{projectSFID}` | `auditor` | Every entry names its CLA Group, and the company when the change belongs to a CCLA or an acknowledgement |
| `GET /cla_groups/{uid}/exports/{name}` | The four `/v4/signatures/project/{claGroupID}/...` CSV and PDF routes, `GET /v4/events/project/{projectSFID}/csv` | `auditor`, and LF staff | Signature lists and activity as CSV, signed PDFs in bulk. See open point 3 |
| `GET /cla_groups/{uid}/signed_documents/{record_uid}` | `GET /v4/signatures/{signatureID}/signed-document` | `auditor`, and LF staff | One signed ICLA or CCLA of the group, as a PDF. 404 when the document does not belong to the group in the path. See open point 8 |
| `GET /cla/templates`, `POST /cla/templates/preview` | `GET /v4/template`, `POST /v4/template/preview` | signed in | The catalogue of standard templates. It belongs to no CLA Group |

## Foundation routes

The check is on `project:{project_uid}`, the foundation. These routes reach every CLA Group of the foundation, so no single CLA Group can guard them.

| Route | Replaces | Check | The service must also |
|---|---|---|---|
| `GET /projects/{project_uid}/cla_activity` | `GET /v4/events/foundation/{foundationSFID}` | `auditor_guard` | The activity of every CLA Group of the foundation, in one paged list |
| `POST /projects/{project_uid}/cla_github_organizations`; `GET`, `PUT`, `DELETE .../{organization}` | `POST`, `PUT .../config`, `DELETE /v4/project/{projectSFID}/github/organizations...` | `writer_guard`. See open point 7 | Connect an organization, change its settings (automatic enabling, branch protection) or remove it |
| `POST /projects/{project_uid}/cla_gitlab_groups`; `GET`, `PUT`, `DELETE .../{group_id}` | `POST /v4/project/{projectSFID}/gitlab/organizations`, `PUT .../gitlab/group/{gitLabGroupID}/config`, `DELETE .../gitlab/organization`, `GET /v4/gitlab/oauth/callback` | `writer_guard`. See open point 7 | As for GitHub. The `POST` takes the one-time code of the GitLab login that Self Serve received, and the service exchanges it itself |

## CCLA routes

The check is on `ccla:{uid}`.

| Route | Replaces | Check | The service must also |
|---|---|---|---|
| `GET /cclas/{uid}` | `GET /v4/signatures/project/{projectSFID}/company/{companyID}` | `auditor` | |
| `PUT /cclas/{uid}` | `PUT .../ecla-auto-create` | `manager` | The settings of the CCLA |
| `GET /cclas/{uid}/document` | `GET /v4/signatures/{signatureID}/signed-document` | `company_auditor` | Serve the signed PDF itself, never a storage link. For the company side |
| `GET /cclas/{uid}/managers` | The two `.../cla-managers` routes | `auditor` | |
| `PUT`, `DELETE /cclas/{uid}/managers/{username}` | `POST .../cla-manager`, `DELETE .../cla-manager/{userLFID}` | `manager` | Keep at least one manager. By exact LF username. Say in the answer of the `PUT` whether the account was found, and limit attempts per caller. No lookup route before it |
| `POST /cclas/{uid}/first_manager/{username}` | `POST .../cla-manager/initial` | `first_manager_guard` | For people who can edit the company, as today. Only for a CCLA that has no CLA Manager, otherwise 409. Also 409 for an imported CCLA whose old list held names, none of them an LF account: the import marks it, and a new CLA Manager is a support request |
| `POST /cclas/{uid}/manager_requests` | `POST .../cla-manager/requests` | signed in | The requester is the caller. Limit how often one caller can ask |
| `GET /cclas/{uid}/manager_requests`; `POST .../{request_uid}/approve`, `.../deny` | `GET .../cla-manager/requests` and its approve and deny routes | `manager` | |
| `POST /cclas/{uid}/approval_requests` | `POST /v4/notify-cla-managers` | signed in | The requester is the caller. E-mails the CLA Managers of this CCLA. Limit how often one caller can ask |
| `GET`, `PUT /cclas/{uid}/approval_list` | `PUT /v4/signatures/project/{projectSFID}/company/{companyID}/clagroup/{claGroupID}/approval-list` | `auditor`, `manager` | |
| `GET /cclas/{uid}/activity` | `GET /v4/company/{companyID}/project/{projectSFID}/events` | `auditor` | |

## Signature routes

The check is on `cla_signature:{uid}`. A signature is an ICLA or an employee's acknowledgement.

| Route | Replaces | Check | The service must also |
|---|---|---|---|
| `GET /cla_signatures/{uid}` | A row of `GET /v4/my-clas` or of a signature list | `auditor` | |
| `GET /cla_signatures/{uid}/document` | `GET /v4/my-clas/{signatureID}/pdf`, `GET /v4/signatures/{signatureID}/signed-document`, `GET /v3/signatures/{claGroupID}/{userID}/icla/pdf` | `signer` | Serve the signer's own signed ICLA. Links in old e-mails forward to My CLAs |
| `POST /cla_signatures/{uid}/invalidate` | `PUT /v4/cla-group/{claGroupID}/user/{userID}/icla`, `PUT /v4/cla-group/{claGroupID}/ecla/{signatureID}/invalidate` | `writer` | Require a reason. E-mail the signer |
| `GET /cla_signatures/{uid}/managers` | `GET /v4/my-clas/{signatureID}/cla-managers` | `auditor` | For an acknowledgement: the CLA Managers of its CCLA |
| `POST /cla_signatures/{uid}/manager_messages` | `POST /v4/my-clas/{signatureID}/cla-manager-requests` | `signer` | E-mail them the signer's message |

## Lists from the query service

The service publishes these records to the search index. It offers no list route for them.

| List | Replaces | Record | Who sees a record |
|---|---|---|---|
| CLA Group search; the CLA Groups of a project | `GET /v4/cla-group/search`, `GET /v4/foundation/{projectSFID}/cla-groups`, `GET /v4/project/enabled/{foundationSFID}`, `GET /v4/company/external/{companySFID}/cla-groups`, `GET /v4/project/external/{externalID}`, `GET /v4/project/name/{projectName}` | `cla_group` | Everyone. Public fields only |
| My CLAs | `GET /v4/my-clas` | `cla_signature` | Only the signer. The query service's direct-grant filter keeps the records the caller has a direct grant on, and on a signature that is `signer`. Access inherited from a CLA Group or a CCLA does not count |
| The ICLAs of a CLA Group | `GET /v4/cla-group/{claGroupID}/icla/signatures`, `GET /v4/signatures/project/{claGroupID}` | `cla_signature` | `auditor` |
| A company's contributors | `GET .../corporate-contributors`, `GET .../contributors` | `cla_signature` | `auditor` |
| A company's CCLAs; the CCLAs of a CLA Group | `GET .../active-cla-list`, `GET /v4/company/{companySFID}/project/{projectSFID}/cla`, `GET /v4/signatures/project/{claGroupID}` | `ccla` | `auditor` |
| Companies | `GET /v3/organization/search`, `GET /v4/company/lookup`, `GET /v4/company/name/{companyName}`, `GET /v3` and `/v4/company/external/{companySFID}`, `GET /v4/company/{companyID}` | `b2b_org` | Not EasyCLA's record |

## Pages in Self Serve, not routes of the service

| Today | After M5 |
|---|---|
| The link on a pull request or merge request (`GET /v2/repository-provider/{provider}/sign/...`, `GET /v4/repository-provider/gitlab/sign/...`) | The check links to the signing page in Self Serve. The old API host redirects the links of open pull requests |
| The Gerrit agreement link (`GET /v2/gerrit/{gerrit_id}/{contract_type}/agreementUrl.html`) | The old API host redirects it to the signing page in Self Serve |
| The return from DocuSign (`GET /v2/return-url/{signature_id}`) | DocuSign returns the browser to a Self Serve page. It reads the signing request (`GET /cla/me/signing_requests/{uid}`) and sends the contributor back to the pull request |
| The page after the GitHub App is installed (`GET /v2/github/installation`) | A Self Serve page |
| The redirect of a GitHub or GitLab login | Self Serve receives it, checks the state it issued, and passes the one-time code to the service |

## Not rebuilt

| Today | Why |
|---|---|
| Create or change a company (`POST /v4/user/{userID}/company` and others) | Not a route of its own. A company is the platform's `b2b_org`. One that is not on the platform yet is found or created through the member service when a CCLA is started for it (`POST /cla/me/signing_requests`), as today |
| Create or change a user (`POST`, `PUT /v3/users`) | The contributor record is created by `PUT /cla/me` |
| A company's admins (`GET /v4/company/{companySFID}/admin`) | A role on the company, held in `b2b_org` |
| Delete a CLA Group, add a Gerrit instance (with `GET /v4/gerrit/repos`) | Support actions, as in M4 |
| The activity of a whole foundation as CSV (`GET /v4/events/foundation/{foundationSFID}/csv`) | No call in the usage snapshot. Self Serve builds this file from the foundation's activity route, as the Project Lens does in M4 |
| Metrics routes | No caller |
| Routes without traffic and without a caller in code | Listed in the usage snapshot. Checked again when the build starts |

## Open points

| # | Point | Proposal |
|---|---|---|
| 1 | Routes under `/cla` | The platform's rule is that an object's path carries no service prefix, and that a service path is for functions that act on no object and are guarded by a team. The three webhooks are public, not guarded by a team. Keep them there; the architects decide. The foundation routes are guarded by a `project`, so after the architecture review of 2026-12-30 they are under the project's path and not under `/cla`. The member service served routes under `/projects/{project_uid}/` in the same way from March to May 2026 (linuxfoundation/lfx-v2-member-service#16). No service does today, so the gateway match is tested on DEV before anything is built on it |
| 2 | Today's Console shows a company's CLA Managers by name to a contributor who picks that company | Do not show them. `POST /cclas/{uid}/approval_requests` e-mails them. Product owner |
| 3 | Exports | LF staff only until the product owner decides for CLA Maintainers |
| 4 | Activity as a route on the object, or from the query service | A route on the object, as for other lists that live inside one object. The activity of a whole foundation is one more route, on the foundation's `project`. An activity entry is more than the history of one indexed record, so activity stays in the service |
| 5 | The caller's own routes | The platform allows them only for the caller's own profile and activity. A signing request is the caller's own activity, and it is not a CLA Group, a CCLA or a signature. The architects decide |
| 6 | Signing entities | One Account can sign under several names, each with its own CCLA for the same CLA Group. See open question 9 in [02](./02-authorization-model.md) |
| 7 | A connected GitHub organization or GitLab group serves every CLA Group of its foundation | Guard connecting, changing and removing it by `writer_guard` on the foundation's `project`, so a CLA Maintainer of one group cannot do it. See open question 11 in [02](./02-authorization-model.md). The architects decide |
| 8 | In the Project Lens only LF staff download a single signed PDF today. The signer and the company read their own without that limit | Decided on 2026-12-31: the limit stays. The signer downloads their own ICLA with `signer`, the company side its CCLA with `company_auditor`, and LF staff use `GET /cla_groups/{uid}/signed_documents/{record_uid}` |
| 9 | Adding a CLA Manager or a CLA Maintainer answers whether the LF account exists | Keep it, with limits: exact username only, only for a caller who already holds the relation, limited per caller. The other way is a pending entry with the same answer in both cases. The architects decide |
