<!-- Copyright The Linux Foundation and each contributor to LFX. -->
<!-- SPDX-License-Identifier: MIT -->

# EasyCLA Service Architecture

Scope: how the EasyCLA service fits into the LFX platform. It covers who calls the service, what the service calls, how each connection is authenticated and authorized, and what data the service owns. It does not cover the code inside the service, the database schema or the steps of the production switch.

## Overview

EasyCLA lets contributors and companies sign a project's Contributor License Agreement, and it gates pull requests, merge requests and Gerrit logins on those signatures.

The EasyCLA service is one backend service: a REST API behind the LFX API gateway, with its own Postgres schema. It keeps its data in Postgres, not in the platform's key-value store, because signing needs transactions, locks and unique keys. It replaces today's EasyCLA API and its DynamoDB tables. It is the source of truth for CLA Groups, corporate CLAs (CCLAs), signatures and everything that belongs to them. Projects, organizations and users stay with the platform services that own them.

The service has three parts, deployed from one repository:

| Part | What it does |
|---|---|
| API | Serves the routes behind the gateway |
| Workers | Send the outbox to NATS, process stored webhook events, and run the scheduled jobs (reconcile, envelope refresh, GitLab token refresh, missed GitHub deliveries) |
| Import job | Copies today's data from DynamoDB into Postgres. It exists only until the switch |

The service has no user interface. Its screens are in Self Serve, a server-side-rendered (SSR) app: the browser authenticates to the Self Serve UI backend with a cookie, and the UI backend holds the user's tokens.

Terms used below:

| Term | Meaning |
|---|---|
| ICLA | The agreement a person signs for themselves |
| CCLA | The agreement a company signs. Its employees are covered once the company approves them |
| Signing entity | The name a company signs a CCLA under. One company can have several |
| CLA Manager | A person who manages one CCLA for the company |
| Approval list | Who a CCLA covers: e-mail addresses, e-mail domains, GitHub or GitLab usernames, GitHub organizations, GitLab groups |
| Acknowledgement | An approved employee's own confirmation that they contribute under the company's CCLA |
| CLA Maintainer | A person who manages the repositories and signatures of one CLA Group |
| Outbox | Rows written in the same transaction as a change, from which a worker publishes to NATS |

## System context

Solid lines exist today. Dashed lines are planned. The service is not built yet, so every line that touches it is dashed. One solid line does not touch the service and is shown for context: the gateway asks OpenFGA for every guarded route. Not drawn: Self Serve reads the lists of CLA Groups, CCLAs and signatures from the query service, with the user's access token.

```mermaid
flowchart LR
    subgraph callers["Callers with a login"]
        ss["Self Serve<br/>UI backend"]
        act["Auth0 action<br/>Gerrit login check"]
    end

    anon["Any client<br/>public reads"]

    subgraph hooks["External providers: webhooks"]
        ghw["GitHub"]
        glw["GitLab"]
        dsw["DocuSign"]
    end

    subgraph edge["LFX API gateway"]
        gw["Traefik and Heimdall"]
    end

    subgraph easycla["EasyCLA"]
        svc["EasyCLA service<br/>API and workers"]
        imp["Import job<br/>until the switch"]
    end

    subgraph stores["Owned stores"]
        pg[("Postgres<br/>schema easycla")]
        s3[("S3 bucket<br/>signed PDFs")]
    end

    subgraph platform["LFX platform services"]
        fga["fga-sync<br/>and OpenFGA"]
        idx["Indexer and<br/>query service"]
        mail["E-mail service"]
        authsvc["Auth service"]
        projsvc["Project service"]
        membersvc["Member service"]
        map["v1 mapping lookup"]
        sss["Sanctions Screening<br/>Service"]
    end

    subgraph apis["External providers: APIs"]
        gh["GitHub API"]
        gl["GitLab API"]
        ds["DocuSign API"]
        dr["DocRaptor API"]
    end

    idp["Auth0"]
    sec[("Cloud secret store")]
    old[("Today's EasyCLA<br/>DynamoDB and S3")]

    ss -. "HTTPS; user's access token; the OpenFGA checks of the route" .-> gw
    act -. "HTTPS; machine access token; member of a team" .-> gw
    anon -. "HTTPS; no login; public fields of a CLA Group" .-> gw
    ghw -. "HMAC signature; no login" .-> gw
    glw -. "secret token; no login" .-> gw
    dsw -. "HMAC signature; no login" .-> gw
    gw -. "HTTP; gateway JWT with the principal, validated by the service; none on webhooks" .-> svc
    gw -- "relation check" --> fga

    svc -. "SQL; own database user" .-> pg
    svc -. "S3 API; IAM role of the service" .-> s3
    svc -. "NATS publish; access messages" .-> fga
    svc -. "NATS publish; index messages, each with a service token" .-> idx
    svc -. "NATS request; send e-mail" .-> mail
    svc -. "NATS request; usernames and linked accounts" .-> authsvc
    svc -. "NATS request; project name and parent" .-> projsvc
    svc -. "NATS request for the name of one b2b_org; HTTPS through the gateway with a machine token to find or create one" .-> membersvc
    svc -. "HTTP; own machine access token" .-> sss
    svc -. "token endpoint; private-key JWT" .-> idp
    svc -. "REST; installation token or own JWT of the GitHub App; login code exchange with the client secret" .-> gh
    svc -. "REST; OAuth token of the connected group; login code exchange with the application secret" .-> gl
    svc -. "REST; JWT grant with an RSA key" .-> ds
    svc -. "HTTPS; API key" .-> dr
    svc -. "AWS API through the secrets operator; IAM role of the service account" .-> sec

    imp -. "read only; cross-account IAM role" .-> old
    imp -. "NATS request; v1 project id to v2 uid" .-> map
    imp -. "NATS request; is this company a b2b_org" .-> membersvc
    imp -. "NATS request; is this username an LF account" .-> authsvc
    imp -. "SQL; own database user" .-> pg
    imp -. "S3 API; IAM role of the service" .-> s3
```

## Integrations

| System | Direction | Purpose | Protocol or subject | Authentication and authorization | Status |
|---|---|---|---|---|---|
| Self Serve UI backend | Inbound | Every screen: contributor signing, Company Lens, Project Lens, My CLAs | HTTPS through the gateway | The user's access token for the gateway audience. Heimdall runs the checks of the route (one relation on the object, on a few routes also a team, none where a login is enough), then passes a gateway JWT with the principal, which the service validates | Planned |
| Auth0 action (Gerrit login check) | Inbound | Is this user covered for this CLA Group | HTTPS through the gateway | Machine access token (client credentials, private-key JWT). Its principal is a `member` of `team:cla_authorization_readers` | Planned |
| Any client | Inbound | Read a CLA Group's public fields and the text of its CLA documents | HTTPS through the gateway | No login needed. Read only, public fields only | Planned |
| GitHub | Inbound | Webhooks of the EasyCLA GitHub App: pull requests, comments, merge queue, installations | HTTPS through the gateway, public rule | HMAC-SHA256 signature with the App's webhook secret, checked by the service | Planned |
| GitLab | Inbound | Merge request webhooks | HTTPS through the gateway, public rule | The hook's secret token, checked by the service | Planned |
| DocuSign | Inbound | Envelope status callbacks | HTTPS through the gateway, public rule | HMAC-SHA256 signature. The service then reads the envelope from DocuSign and trusts only that answer | Planned |
| Postgres | Owned | All data of the service | SQL, schema `easycla` on the platform's shared instance | The service's own database user; password from the secret store | Planned |
| S3 bucket | Owned | Signed PDFs and CLA document PDFs | S3 API | IAM role of the service's Kubernetes service account. Private bucket, no public or presigned links | Planned |
| Cloud secret store | Outbound | Every secret of the service | AWS API, through the platform's secrets operator, which copies the secrets into the service's Kubernetes secret | IAM role of the service's Kubernetes service account. No stored credential for the store | Planned |
| fga-sync and OpenFGA | Outbound | Publish the relations of the service's three object types | NATS `lfx.fga-sync.update_access`, `lfx.fga-sync.delete_access` | NATS in the cluster, no per-client credential (see below the table), as the platform does today | Planned |
| Indexer and query service | Outbound | Publish `cla_group`, `ccla` and `cla_signature` records for lists and search | NATS `lfx.index.cla_group`, `lfx.index.ccla`, `lfx.index.cla_signature` | NATS in the cluster. Every index message carries a service token in its `authorization` header: the indexer refuses a message without one | Planned |
| E-mail service | Outbound | All e-mail | NATS request `lfx.email-service.send_email` | NATS in the cluster, no per-client credential (see below the table). Templates are in this repository | Planned |
| Auth service | Outbound | Resolve an e-mail address to an LF username; read the GitHub and GitLab accounts linked to an LF account | NATS request `lfx.auth-service.email_to_username`, `lfx.auth-service.user_account.read` | NATS in the cluster, no per-client credential (see below the table). Narrow lookups for one user | Planned. The lookup exists; it returns a login name today, not the account id |
| Project service | Outbound | Name and parent of one project, to validate the projects of a CLA Group | NATS request `lfx.projects-api.get_name`, `lfx.projects-api.get_parent_uid` | NATS in the cluster, no per-client credential (see below the table). Narrow lookups for one project | Planned |
| Member service | Outbound | Name of one `b2b_org`, to confirm the company a CCLA is signed for | NATS request, one `b2b_org` by uid | NATS in the cluster, no per-client credential (see below the table). The lookup does not exist yet | Planned |
| Member service | Outbound | Find or create the `b2b_org` of a company that is not on the platform yet, when a signed-in user starts a CCLA for it | HTTPS through the gateway, `POST /b2b_orgs/find-or-create` | Machine access token of the service (client credentials, private-key JWT). Its principal is a `member` of the team that guards the route | Planned. The route exists, and today's EasyCLA calls it |
| Member service | Outbound | The administrators of one `b2b_org`, to e-mail them an invitation to start a CCLA | HTTPS through the gateway, `GET /b2b_orgs/{uid}/settings` | Machine access token of the service, as in the row above. The route is guarded by a relation on that `b2b_org`, so the service's principal needs it on every company: to agree with the platform | Planned. The route exists. Today's EasyCLA reads a company's administrators from ACS |
| Sanctions Screening Service | Outbound | Sanctions status of a company. As today, a flagged company cannot sign, its CCLAs are read-only and its acknowledgements do not count in a check. The service asks when a CCLA is requested or signed and when a person acknowledges under one, and keeps the answer on the signing entity | HTTP in the cluster | Access token from Auth0 for the screening service's audience, with the service's own machine client | Planned |
| Auth0 | Outbound | Tokens for the Sanctions Screening Service and for the gateway | OAuth2 token endpoint | Client credentials with private-key JWT | Planned |
| GitHub | Outbound | Commit statuses and comments on pull requests, commit authors, an author's public organizations, the account that holds a username, merge queue | REST | Installation access token of the EasyCLA GitHub App, limited to the App's permissions and to the repositories of that installation. Missed deliveries are read and sent again with the App's own short-lived JWT | Planned |
| GitHub | Outbound | Learn which GitHub account is signing | REST | One-time login code, exchanged with the client secret. The user token is used once and discarded | Planned |
| GitLab | Outbound | Commit statuses and comments on merge requests, webhooks of connected projects, the account that holds a username, an author's direct membership of a connected group | REST | OAuth token of the connected GitLab group, stored encrypted | Planned |
| GitLab | Outbound | Learn which GitLab account is signing; connect a group | REST | One-time login code, exchanged with the application secret | Planned |
| DocuSign | Outbound | Create envelopes, read their status, void them, download signed PDFs | REST | JWT grant: integration key and RSA private key of the EasyCLA DocuSign account | Planned |
| DocRaptor | Outbound | Turn the text of a CLA into a PDF, when the documents of a CLA Group are created or changed and for a preview | HTTPS REST | API key of the EasyCLA DocRaptor account. Only the CLA text and the project's details are sent, nothing about signers | Planned |
| Today's EasyCLA (DynamoDB, S3) | Outbound | Source of the import | AWS API | Read-only IAM role in the EasyCLA account, assumed by the import job | Planned, until the switch |
| v1 mapping lookup | Outbound | Map a Salesforce project id to a v2 project uid during the import | NATS request `lfx.lookup_v1_mapping` | NATS in the cluster, no per-client credential (see below the table) | Planned, until the switch |
| Member service and auth service | Outbound | During the import: confirm that a company is a `b2b_org`, and that a stored username is an LF account | NATS request `lfx.member.b2b_org_lookup`, `lfx.auth-service.user_account.read` | NATS in the cluster, no per-client credential (see below the table) | Planned, until the switch. Both lookups exist |

NATS on the platform has no per-client credentials today. A connection is possible only from inside the cluster, and that is its only limit. So the service sends over NATS only what it owns (the relations and records of its three types, and e-mail to send), and it asks only narrow questions: one name, one id, one user's accounts.

The service calls no v1 service. Organizations are the platform's `b2b_org`. The service keeps no organization records and never changes one. When a signed-in user starts a CCLA for a company that is not on the platform yet, the service asks the member service to find or create the `b2b_org`, as today's EasyCLA does. When a contributor asks the administrators of a company to start a CCLA, the service reads who they are from the member service. Both calls are made with the service's own machine identity and are limited per caller.

The service writes no LDAP group. Gerrit learns who is covered from the Auth0 login action, as today. The group updates that today's system still sends to the LF LDAP groups are not rebuilt.

A new CCLA is always signed for a `b2b_org`. An imported company that the platform does not know as a `b2b_org` keeps its CCLAs and signatures: they are legal records and still decide pull request checks. Such a CCLA has no `b2b_org` reference. Its CLA Managers find it in the list of the CCLAs they manage and use its routes like any other CCLA. Nobody reads it through a role on the company, because the platform has no company to hold that role. About 470 of the approved CCLAs are in this group today: about 390 CCLAs of 361 Accounts that the platform does not know, and 75 CCLAs of companies whose record has no usable Account id.

## Inbound

### Routes and their guards

Each of the three object types has its own root path, named after the type. A route guarded by a relation on a project is under that project's path, with a name that starts with `cla_`. The EasyCLA service serves those routes itself: its route at the gateway matches exactly these paths, and every other path under `/projects/` stays with the project service. Routes that check no relation on an object are under `/cla`.

| Routes | Guard at the gateway |
|---|---|
| `GET /cla_groups/{uid}` and its CLA documents | None. Public fields only |
| `POST /cla_groups` | `writer_guard` on the `project` named in the request, and `member` on `team:lf-staff` |
| `GET /cla_groups/{uid}/exports/{name}`: signature lists and activity as CSV, signed PDFs in bulk | `auditor` on `cla_group:{uid}`, and `member` on `team:lf-staff` |
| `GET /cla_groups/{uid}/signed_documents/{record_uid}`: one signed ICLA or CCLA of the group, as a PDF | `auditor` on `cla_group:{uid}`, and `member` on `team:lf-staff` |
| Other routes under `/cla_groups/{uid}` | `writer`, `maintainer` or `auditor` on `cla_group:{uid}` |
| `GET /projects/{project_uid}/cla_activity`: the activity of every CLA Group of a foundation, in one paged list | `auditor_guard` on `project:{project_uid}` |
| Routes under `/projects/{project_uid}/cla_github_organizations` and `/projects/{project_uid}/cla_gitlab_groups`: connect, change or remove one | `writer_guard` on `project:{project_uid}` |
| `GET /cclas/{uid}/document`: the signed CCLA, as a PDF | `company_auditor` on `ccla:{uid}` |
| Other routes under `/cclas/{uid}` | `manager`, `auditor` or `first_manager_guard` on `ccla:{uid}` |
| `GET /cla_signatures/{uid}/document`: the signed ICLA, as a PDF | `signer` on `cla_signature:{uid}` |
| Other routes under `/cla_signatures/{uid}` | `writer`, `auditor` or `signer` on `cla_signature:{uid}` |
| `GET /cla/authorizations/{cla_group_uid}/{username}` | `member` on `team:cla_authorization_readers` |
| `/cla/me/...` | A signed-in user. No object |
| `GET /cla/templates`, `POST /cla/templates/preview` | A signed-in user. The catalogue of standard CLA texts belongs to no object |
| `POST /cclas/{uid}/manager_requests`, `POST /cclas/{uid}/approval_requests` | A signed-in user. The caller asks the CLA Managers of that CCLA for something |
| `POST /cla/webhooks/github`, `/gitlab`, `/docusign` | None. The service verifies each call |

Every guard checks one relation on one object. A route that needs two conditions has two checks at the gateway. The service decides nothing about who may act on an object. What it checks itself are rules about the state of the data, the same for every caller the gateway lets through, such as the 409 below.

LF staff is such a second condition: membership of the platform team `team:lf-staff`, checked after the relation on the object. As today, it limits creating a CLA Group, the exports and the download of a signed PDF on the project side. A signed PDF holds personal data, so reading a record does not open its PDF. The signer downloads their own signed ICLA, and the company side downloads its signed CCLA, each on the route of that object. On the project side a signed PDF is downloaded through its CLA Group, and only by LF staff. The service answers 404 when the document does not belong to the CLA Group in the path.

One route under `/cclas/{uid}` names the first CLA Manager of a CCLA that has none. It is guarded by `first_manager_guard`. The service answers 409 when the CCLA already has a CLA Manager: that is a rule about the state of the CCLA, not about the caller. An imported CCLA whose list of CLA Managers held names, none of them an LF account, answers 409 too, as today. The import marks such a CCLA, and a new CLA Manager for it is a support request. This is a route of its own, not the route that adds a CLA Manager: the two have different callers and different limits. The check and the insert are one transaction, so two calls at once give one CLA Manager and one 409.

The routes under `/projects/{project_uid}/` are guarded by a relation on the project in the path. The gateway checks it on that project, whichever project that is. The service then checks the state. For organizations and groups the project in the path is a foundation, which is a project that a CLA Group was created under, or a project of one of that foundation's CLA Groups, and the service finds the foundation from it. This is today's rule, and most organizations are connected through a project of a CLA Group and not through the foundation. The service answers 409 to connecting an organization or group when the project in the path is neither, and 404 when an organization or group does not belong to that foundation. `cla_activity` lists the CLA Groups whose foundation is the project in the path, and is empty for any other project.

On every route that is not public the service validates the gateway JWT (its signature with Heimdall's keys, the issuer and the service's audience) and refuses a request without a valid one.

The service reads the principal from the gateway JWT in three cases only:

- **The caller's own routes (`/cla/me`).** They hold the caller's contributor record, the caller's linked accounts, what the caller still needs for one CLA Group, and the caller's signing requests. They read and write only the caller's own records, which include the caller's own acknowledgement and the imported records that are attached to the caller. They never change a CLA Group, a CCLA or another person's signature. One of them returns a fact about other objects: for a company the caller picks, which of its signing entities have a signed CCLA for one CLA Group. That fact is not confidential: a contributor needs it to pick the right company.
- **Requests on behalf of the caller.** A signing request, a request to become a CLA Manager and a request for approval record the caller as the requester. The caller needs no relation to ask. What is created gives the caller no permission until someone with the permission acts on it.
- **The activity log.** Every change to a CLA Group, a CCLA or a signature records who made it. The principal is used only to write that entry. Whether the change is allowed was decided by the guard. Every entry names its CLA Group, and the company when the change belongs to a CCLA or an acknowledgement, so the activity of a CLA Group, of a CCLA and of a foundation all show it.

An impersonated session is read-only. When LF staff view Self Serve as another user, the access token is issued for that user by token exchange (RFC 8693). Reads run as that user, so support sees what the user sees. No write is accepted with such a token: the activity log would record the wrong person. The gateway refuses such a token on every write route of the service, so the rule does not depend on each route of the UI. This is planned and needs two platform changes: the token exchange names the staff member in the token, in the `act` claim, and the gateway reads that claim. Today the gateway JWT carries only the principal. Self Serve refuses every CLA write during impersonation too, as it does for the other products. Creating a person's contributor record and attaching imported records to it is a write too, `PUT /cla/me`, so it never runs in an impersonated session: support sees only what is already attached.

The service serves no collection of its three types. The CLA Groups, CCLAs and signatures a caller may see come from the query service, My CLAs included. What the service serves itself are the lists inside one object (its CLA Managers, its approval list, its repositories), the exports, and activity. The platform can keep a history of an indexed record, but an activity entry is more than a change of one record: it also covers approval lists, CLA Managers, CLA Maintainers, repositories and requests, and it names its CLA Group and its company, so that one list can show a CLA Group, a CCLA or a whole foundation.

- **Ids.** A CLA Group, a CCLA and a signature keep the ids they have today, and a signing entity keeps today's company id. A project is named by its v2 project uid and a company by its `b2b_org` uid. No route takes a Salesforce project id.
- **Refusals.** A refusal that a client must tell apart, such as a sanctioned company or a nominated CLA Manager without an LF account, has a stable code in the error body. The codes are part of the API design and are fixed before Self Serve builds against them.
- **Adding a person.** A CLA Manager or a CLA Maintainer is added by exact LF username, never by an e-mail address and never by a search. The answer says when no such account exists. Only a caller who already holds `manager` or `maintainer` on that object gets that answer, and attempts are limited per caller.

### Public routes

Five routes need no login. Two only read: a CLA Group's public fields and the text of its CLA documents. The public fields are its name and description, the CLA types it offers with their switches, and its projects. They hold no personal data. The two routes return nothing else and change nothing. The other three are the webhooks, all for machines, and the rest of this section is about them. Nothing a browser opens is a route of the service: links in pull requests and e-mails, the page GitHub shows after the App is installed, and every OAuth redirect end in Self Serve.

For a webhook the Heimdall rule runs `anonymous_authenticator` and `allow_all`. No user is authenticated and no gateway JWT is created, so the service has no principal on these routes and never reads one. Every path of the service is listed explicitly in its RuleSet, so no route depends on the gateway's default rule. The request body limit is set per route, because a GitHub event can be large. The two public reads use the same rule as other public reads on the platform: a token is accepted when it is sent, and none is required.

| | GitHub | GitLab | DocuSign |
|---|---|---|---|
| What proves the caller | `X-Hub-Signature-256`: HMAC-SHA256 of the body with the webhook secret of the EasyCLA GitHub App, compared in constant time | `X-Gitlab-Token`: the secret token the service set when it created the hook, compared in constant time | `X-DocuSign-Signature-1`: HMAC-SHA256 of the body with the HMAC key of the EasyCLA DocuSign account |
| What the call can do | Store one event. A worker then reads the pull request from GitHub with the App's own token and sets the check | Store one event. A worker then reads the merge request from GitLab with the group's token and sets the status | Name one envelope. The service reads that envelope's status from DocuSign with its own credentials and acts only on that answer |
| Replay | The delivery id (`X-GitHub-Delivery`) is stored with a unique key, so a repeated delivery is answered and not processed again. The result is always computed from the current state, so an old event cannot bring back an old result | As for GitHub, with the event id of the delivery | A repeated or forged call only makes the service read the envelope again. An envelope the service did not create is ignored without a call to DocuSign. A signed envelope is final |
| Where the secret lives | Cloud secret store, delivered to the service by LFX secrets management | Cloud secret store, one secret per environment | Cloud secret store |
| Rotation | The service accepts two webhook secrets at a time: the new one is added, GitHub is changed, the old one is removed | A job sets the new token on every hook through GitLab's API, while the service accepts both | As for GitHub: two keys are valid during the change |

Secrets never fall back to a default or to a value in configuration. Signature checks cannot be switched off in a deployed environment, and there is no test mode that accepts unsigned calls.

What each webhook could be misused for:

| Route | State it changes | Concurrent or repeated calls |
|---|---|---|
| GitHub webhook | A stored event; later a commit status and a comment on a pull request the App is installed on | Events of one pull request are processed one at a time. Each run recomputes the result from current data, so order does not matter |
| GitLab webhook | A stored event; later a status on a merge request of a connected group | As for GitHub |
| DocuSign webhook | A signing request becomes a signature or a CCLA | The signing request row is locked while the result is applied. One signing request creates at most one signature or CCLA, enforced by a unique key. A new CCLA is created under a lock on its signing entity, taken before the lock on the request, and only when that entity has no valid CCLA for the CLA Group, so two people of one company cannot create two. The first CLA Manager is written in the same transaction |

No public route takes the name of an administrator or of a first user from its caller. The DocuSign callback only makes the service read the envelope: the first CLA Manager is the signed-in user who started the request.

### GitHub or GitLab login while signing

A contributor's own signature covers a GitHub or GitLab account only when the contributor has proven that account with a login. In a pull request this happens while signing. Two cases need no login, as today: an account that a CLA Manager names on an approval list (see Acknowledgements), and an account on an imported record, which the check keeps matching.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant SS as Self Serve UI backend
    participant GH as GitHub
    participant GW as API gateway
    participant CLA as EasyCLA service

    B->>SS: Open the signing page from the pull request
    Note over B,SS: LF login (OIDC). Tokens stay in the UI backend
    SS->>B: Redirect to GitHub with state and PKCE challenge
    Note over SS: state and PKCE verifier are kept in the user's session
    B->>GH: Login, or silent when approved before
    GH->>B: Redirect to Self Serve with a one-time code and state
    B->>SS: Code and state
    SS->>SS: Compare state with the session, use it once
    SS->>GW: POST /cla/me/identities/github (code, PKCE verifier) with the user's access token
    GW->>CLA: Gateway JWT with the principal
    CLA->>GH: Exchange code, client secret and verifier for a user token
    CLA->>GH: Read the account id, login and verified e-mail addresses
    CLA->>GH: Revoke the user token
    CLA->>CLA: Store the account on the caller's contributor record
    CLA->>SS: The linked account
```

- **Which client.** One GitHub OAuth App of EasyCLA for the environment. It is the OAuth App that today's contributor login uses, so an approval that a contributor gave before still holds. It is not the EasyCLA GitHub App that organizations install: that App works on pull requests and never logs a person in. The client id is public and is used by Self Serve to start the login. The client secret is held only by the EasyCLA service.
- **Scopes.** `user:email` only: the account's identity and its e-mail addresses. No access to repositories or organizations.
- **The GitHub token.** It is used for two reads, then revoked. It is never stored, logged or returned.
- **Binding to the browser.** `state` and the PKCE verifier live in the user's Self Serve session. A code from another browser fails the state check, and GitHub refuses it without the matching verifier.
- **Linking.** The account is stored by GitHub's numeric account id, on the contributor record of the principal in the gateway JWT. The service never accepts an account id or a username from the request. An account that is already on another LF user's record is refused and nothing changes.
- **GitLab** works the same way, with the application secret of EasyCLA's GitLab application and the `read_user` scope.

An account linked to the LF account in the user's profile counts as proven too: linking it was a login with that account. The service reads those accounts from the auth service. For this the auth service has to return the account id of a linked account, which is planned: today it returns only the login name of a linked GitHub account. The service binds a signature to the account id, which stays the same when an account is renamed.

### Sessions and tokens

| Component | Session | ID token | Access token | Refresh token |
|---|---|---|---|---|
| Browser | Self Serve session cookie (HttpOnly) | Not readable by page scripts | Not readable by page scripts | Not readable by page scripts |
| Self Serve UI backend | The user's session, as today | In the session | In the session. Sent to the gateway on each call | In the session |
| API gateway | None | Not received | Validated. Replaced by a gateway JWT for the service | Not received |
| EasyCLA service | None. No cookies | Not received | Not received. It gets only the gateway JWT with the principal | Not received |

The service adds no user-facing component. It never forwards the gateway JWT to another service: every outbound call uses the service's own credentials.

## Outbound

| Credential | Used for | Lifetime | Delivery and rotation |
|---|---|---|---|
| Database user | Postgres | The password changes every 30 days | Cloud secret store. The platform changes the password by itself, as for every database of the platform |
| IAM role of the service account | S3 bucket | Short-lived tokens from the cluster | No stored secret |
| Machine client (private-key JWT) | Tokens for the Sanctions Screening Service and for the two routes of the member service | Access token about one hour | Key in the cloud secret store. LFX secrets management makes a new key pair every quarter, by itself. Two keys are valid at a time, so the change has no downtime |
| Service token for index messages | The `authorization` header of every index message | Long-lived today | Cloud secret store, as the Mentorship service has it. The platform plans short-lived service tokens issued by Heimdall, and the service moves to them when they exist |
| GitHub App private key | Installation access tokens (one hour each), and the App's own JWT for the missed-delivery job | Long-lived key | Cloud secret store. Changed by hand every quarter. GitHub allows several keys at a time, so the change has no downtime |
| GitHub login client secret | Code exchange at login | Long-lived | Cloud secret store. Changed by hand every quarter. The new secret is created before the old one is deleted |
| GitLab application secret | Code exchange at login and when a group is connected | Long-lived | Cloud secret store. Changed by hand every quarter. GitLab replaces the secret at once: until the service has the new one, a login or a token refresh fails and is tried again |
| GitLab group OAuth tokens | Calls for one connected group | Access token two hours, refreshed by a job | In Postgres, encrypted by the service with a key from the cloud secret store |
| DocuSign RSA key | JWT grant, access token one hour | Long-lived key | Cloud secret store. Changed by hand every quarter. DocuSign allows several keys at a time, so the change has no downtime |
| DocRaptor API key | PDF of a CLA text | Long-lived | Cloud secret store. Changed by hand every quarter. A PDF request that fails during the change is tried again |
| Read-only role in the EasyCLA account | Import | Short-lived tokens | No stored secret. Removed after the switch |
| None for NATS | Publishing and lookups inside the cluster | | The platform's NATS has no per-client credentials today |

Every secret reaches the service the same way: LFX secrets management writes it to the cloud secret store, the cluster reads it from there within ten minutes, and the pods start again when it has changed. In the cluster only the service's own role can read these secrets. Two credentials change by themselves: the database password every 30 days and the key of the machine client every quarter. The keys of GitHub, GitLab, DocuSign and DocRaptor are changed by hand on the day of that quarterly run, because LFX secrets management has no rotation for these providers. The webhook secrets are changed on the same day, as described under Public routes.

Every call to a provider or a platform service is made with the service's own authority, never with an LF user's token. Two provider tokens come from a person. The token of a GitHub or GitLab login while signing is used for the two reads of that flow and then revoked. The token of a connected GitLab group is the one that the person who connected the group granted, and it is used only for that group. A user's identity is passed to another service only as data, for example the recipient of an e-mail.

## Authorization model

The gateway decides. The model has three new types. A type exists only where single objects need their own permissions; everything else belongs to one of the three and is checked on it.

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

Nothing is added to the existing `b2b_org` type, and the service writes no tuple on it. A role is held on one object. A CLA Manager holds a role on one CCLA, not on the company, so a CLA Manager reads and changes the CCLAs they manage and no other. The people with a role on the company read all its CCLAs. A person who starts a CCLA becomes its first CLA Manager, so being a CLA Manager of one CCLA says nothing about the company's other CCLAs, their approval lists or their employees.

To show a CLA Manager their companies, Self Serve asks the query service for the CCLAs on which the person holds `manager` directly. That list needs no relation on `b2b_org`, and it includes a CCLA whose company the platform does not know.

| Type | One object is | Relation | Who holds it | What it guards |
|---|---|---|---|---|
| `cla_group` | A CLA Group | `writer` | People with the Manage role on any project of the group | Change the group, its CLA documents and its projects |
| | | `maintainer` | The group's CLA Maintainers, and its writers | Repositories, invalidate an ICLA, add and remove CLA Maintainers, notification switches |
| | | `auditor` | People with the View role on any project of the group, and everyone above | Read the group's repositories, signatures and activity |
| `ccla` | One signed corporate CLA: of one signing entity of a company, for one CLA Group | `manager` | The CLA Managers of this CCLA | CLA Managers, approval list, settings |
| | | `company_auditor` | Its managers, and the people who can view or edit the company | Download the signed CCLA |
| | | `auditor` | The company side above, and the auditors of its CLA Group | Read the CCLA, its managers, approval list and activity |
| | | `first_manager_guard` | The people who can edit the company | Name the first CLA Manager of a CCLA that has none. It is also part of `auditor`, so the same people read the CCLA |
| `cla_signature` | An ICLA, or an employee's acknowledgement under a CCLA | `signer` | The person who signed | Message the company's CLA Managers; the My CLAs list; download their own signed ICLA |
| | | `writer` | ICLA: the group's maintainers. Acknowledgement: the CCLA's managers | Invalidate it |
| | | `auditor` | The signer, and the auditors of its CLA Group or CCLA | Read it |

An ICLA carries only `cla_group`, and an acknowledgement carries only `ccla`. So CLA Maintainers invalidate ICLAs, and CLA Managers invalidate their employees' acknowledgements.

A CLA Group has no `viewer`: what it shows to everyone is public and needs no check. Repositories, CLA Managers, CLA Maintainers, approval lists, CLA documents and activity are not types. They live inside a CLA Group or a CCLA and are guarded by it.

A connected GitHub organization or GitLab group does not live inside one CLA Group. As today, it belongs to a foundation and serves every CLA Group of that foundation, while each repository is in one CLA Group: 4 organizations have enabled repositories in several CLA Groups today, one of them in 13. So enabling a repository is guarded by its CLA Group, but connecting an organization, removing it and changing its settings (automatic enabling, branch protection) reach every one of those CLA Groups. A CLA Maintainer of one group must not be able to do that, so the guard is not on the CLA Group. It is `writer_guard` on a `project`, with no new type: on the foundation or, as today, on a project of one of its CLA Groups.

### Today's roles

| Today (ACS role) | In this model |
|---|---|
| `project-manager`, `community-program-manager`, `lf-program-manager`, `cla-program-manager`, `formation-team`, `admin` | The Manage role on the project, so `writer` on its CLA Group |
| `lf-executive`, `lf-admin`, `lf-operations` | The platform's staff teams on the project: Manage gives `writer`, View gives `auditor` |
| `viewer` | The View role on the project, so `auditor` |
| `cla-manager`, for a company and a project | `manager` on the company's `ccla` for that CLA Group |
| `cla-manager-designee` | No relation. It is the person who started a CCLA signing request. Starting one needs only an LF login (see Signing with DocuSign). A person who is asked to start one gets an e-mail and no role |
| `lf-staff` | Membership of `team:lf-staff`, a second check at the gateway on the routes that are for LF staff only |
| `cla-signatory` | No relation. The signatory signs in DocuSign and needs no LFX permission |
| `company-admin`, `contact` | Not EasyCLA's. They are roles on the company, held on `b2b_org` by the member service. People who can view the company read its CCLAs, and people who can edit it can name the first CLA Manager of a CCLA that has none. In the platform's model these roles reach across a company's parent and child organizations, and they include its membership key contacts and the staff teams that hold a role on organizations |
| CLA Maintainer (new) | `maintainer` on one `cla_group`. It never reaches another group |
| Gerrit login check (machine client) | `member` of `team:cla_authorization_readers` |

### What the service publishes

Every relation is derived from a row in Postgres and published through the outbox.

| Row in Postgres | Tuple published |
|---|---|
| A project of a CLA Group | `project` on `cla_group` |
| A CLA Maintainer | `maintainer` on `cla_group` |
| A signed CCLA | `cla_group` and `b2b_org` on `ccla` |
| A CLA Manager | `manager` on `ccla` |
| A signed ICLA | `cla_group` and `signer` on `cla_signature` |
| An acknowledgement | `ccla` and `signer` on `cla_signature` |

The service writes tuples only on objects of its own three types. The `project` and `b2b_org` references are tuples on those objects too, so no other service changes anything for them.

### Indexed records

| Resource type | Who the query service shows it to | Notes |
|---|---|---|
| `cla_group` | Everyone (`public`) | Public fields only |
| `ccla` | `auditor` on `ccla:{uid}` | The same relation guards `GET /cclas/{uid}` |
| `cla_signature` | `auditor` on `cla_signature:{uid}` | Holds a name and an e-mail address. My CLAs is the same records, narrowed to the caller's direct `signer` grant |

The record of an acknowledgement says whether it still counts: its CCLA is approved, its company is not flagged for sanctions, and an approval list still names the person. When a CCLA, its approval list or the sanctions status of its company changes, the acknowledgements under it are indexed again, so My CLAs shows the new state.

## Flows

### A change and its permissions

```mermaid
sequenceDiagram
    autonumber
    participant API as API
    participant PG as Postgres
    participant W as Outbox worker
    participant N as NATS
    participant F as fga-sync
    participant I as Indexer

    API->>PG: One transaction: the change, an activity entry, an outbox row naming the object
    API-->>API: Answer the caller
    W->>PG: Take one object that has unsent rows, and lock it
    W->>PG: Read the object's current relations and record
    W->>N: Publish the access message
    N->>F: Deliver
    F->>F: Replace the object's tuples with the published state
    W->>N: Publish the index message
    N->>I: Deliver
    W->>PG: Mark the rows it found as sent, release the object
```

- **What is sent.** An access message carries the full set of relations of one object of the service's own types, not a difference. An index message carries the full record. Removing an object sends a delete for both.
- **Outbox rows.** An outbox row names an object, not a state. The worker locks the object, reads its committed state from Postgres and publishes that. One object is held by one worker at a time. The reconcile job does not publish: it writes outbox rows like any other change.
- **Order.** So each message carries the newest state at the moment it is sent, and the messages of one object leave one after another. No writer, the reconcile job included, can send an older state after a newer one. A change that commits while a message is being sent has its own row, which stays unsent and is published next.
- **Duplicates and redelivery.** Delivery is at least once, and the same full state applied twice has no effect. fga-sync reads all access messages from one stream, in one order, with one message in flight. A message it retries is therefore applied before any later one, and a retry cannot bring back a removed permission. The indexer retries a failed message for a few seconds without holding back later ones, so an older record can land after a newer one. Then a list can show old data until that object is published again. It cannot show a record to someone who lost access, because the query service checks the relation in OpenFGA for every record it returns.
- **Retries.** A row stays unsent until NATS has stored the message. The worker retries with a growing delay.
- **Failure.** A row that keeps failing raises an alert and does not block the rows of other objects.
- **Repair.** fga-sync and the indexer drop a message after their last retry. So a scheduled reconcile run writes an outbox row for every object that changed or was removed in the last two days. A changed object has its current state published once more, and a removed object has its delete sent once more. The run finds removed objects in the record of published objects, where they stay for that time, marked as removed. A full run covers every object, and sends a delete for every published object that has no row any more. It is started by hand, after an import or to rebuild OpenFGA or the search index from Postgres. It is sent at a limited rate, because fga-sync applies one message at a time for the whole platform.
- **Delay.** A new or removed permission takes effect when fga-sync has applied the message, shortly after the change. The answer to the caller does not wait for it. A check can also give the earlier answer for up to about ten seconds, because OpenFGA keeps the results of checks that long. So the answer to a create holds the whole new object, and Self Serve continues from that answer. When the next call on an object that was just created is refused, Self Serve tries it again a few times before it shows the refusal.

### From a webhook to the check on a pull request

```mermaid
sequenceDiagram
    autonumber
    participant GH as GitHub
    participant GW as API gateway
    participant API as API
    participant PG as Postgres
    participant W as Event worker

    GH->>GW: POST /cla/webhooks/github
    GW->>API: Public rule, no principal
    API->>API: Check the HMAC signature
    API->>PG: Store the event, unique by delivery id
    API-->>GH: 2xx
    W->>PG: Take the next event of this pull request
    W->>GH: Read the commits and authors with the installation token
    W->>PG: Find each author's signature or approval
    W->>GH: Set the commit status, update the comment
    W->>PG: Mark the event done
```

- **Answer first.** The event is stored and answered before any work, so GitHub's time limit for an answer is always met.
- **Order and duplicates.** Events of one pull request are worked one at a time. The result is computed from the current commits and the current signatures, never from the event's content, so a late or repeated event cannot set an old result.
- **Retries.** A failed event is retried with a growing delay. An event that keeps failing stays stored with its error and raises an alert.
- **Missed events.** GitHub does not retry a delivery that failed. A scheduled job asks GitHub for failed deliveries of the App and has them delivered again. It calls GitHub as the App itself, with a short-lived JWT signed by the App's private key: GitHub accepts no installation token for these two calls.
- **Signatures and checks.** When a signature, an approval list, a CCLA or the sanctions status of a company changes, the worker runs the open pull requests of the affected contributors again.
- **What the check reads.** The check only reads: it never creates a signature or an acknowledgement. Besides signatures and approval lists it uses, as today:
  - the skip rules of the GitHub organization, which let bots pass;
  - the co-authors of a commit, where the organization has that switched on;
  - the author's public GitHub organizations, for an approval list entry that names an organization. GitHub is asked for them, and when that call fails the entry does not match;
  - the author's direct membership of a GitLab group, for an approval list entry that names a group. GitLab is asked with the token of that group, so the group must be a connected one. When it is not connected or the call fails, the entry does not match;
  - the sanctions flag of the company: an acknowledgement under a flagged company does not count.
- **Document versions.** A signature counts whatever version of the CLA document it was signed under, as today. 30% of the signed ICLAs are under an older major version than their CLA Group's current document. The version matters only when a person signs again.
- GitLab follows the same steps with the group's token.

### Signing with DocuSign

```mermaid
sequenceDiagram
    autonumber
    participant SS as Self Serve UI backend
    participant API as API
    participant PG as Postgres
    participant DS as DocuSign
    participant J as Refresh job
    participant S as S3 bucket

    SS->>API: POST /cla/me/signing_requests
    API->>PG: Insert the signing request, or take the open one (unique key)
    API->>DS: Only when the request has no envelope: create one that carries the request's uid
    API->>PG: Store the envelope id
    API-->>SS: The signing link
    DS->>API: POST /cla/webhooks/docusign (through the gateway)
    API->>DS: Read the envelope status
    API->>PG: Lock the signing request, for a CCLA its signing entity first. If completed, create the signature or the CCLA once, with its PDF marked pending
    J->>DS: For every open request: read the envelope status
    J->>PG: Apply it the same way
    J->>DS: For every pending PDF: download it
    J->>S: Store the PDF
    J->>PG: Mark the PDF stored
```

- **The webhook is only a trigger.** The state comes from DocuSign's answer to the service's own call.
- **One envelope.** The signing request is written before DocuSign is called. A unique key allows one open request per person, CLA Group and what is signed: an ICLA, or the CCLA of one signing entity. So two calls at the same time get the same row, and requests for two signing entities never share an envelope. Only the call that holds the request creates its envelope. The other one waits and gets the same signing link. The document version is not part of the key, so a person never holds two open envelopes for one agreement.
- **A changed document.** When the CLA document has changed since the request was opened, the next call replaces the request, in this order. It takes the locks, for a CCLA the signing entity before the request, and reads the envelope's status at DocuSign. A completed envelope is recorded like any other, and the call answers that the agreement is signed: the signature counts, as every signature under an older version does. An unfinished envelope is voided, and only after DocuSign has confirmed that is the request closed and a new one opened. DocuSign refuses to void a completed envelope, so a signing that finishes in between is recorded and not lost. When DocuSign cannot be reached, nothing changes: the request stays open and the call fails.
- **A lost envelope id.** Every envelope carries the uid of its signing request. If the service stops after DocuSign created the envelope and before the id is stored, the next call or the refresh job finds the envelope at DocuSign by that uid and stores the id. No second envelope is created.
- **One result.** The signing request row is locked while a result is applied, and one request creates at most one signature or CCLA. The webhook and the refresh job can run at the same time without creating two. For a CCLA, the row of the signing entity is locked first and the signing request after it, on every path that can complete or close a request: the webhook, the refresh job and the replacement after a changed document. All of them take the locks in that one order, so two signers of one company cannot block each other.
- **One CCLA.** Signing requests are per person, so two people of one company can each hold an open envelope for the same CCLA. The first envelope that is completed creates it. The transaction that creates a CCLA holds the lock on its signing entity, taken first, and goes on only when that entity has no valid CCLA for the CLA Group. It also closes every other open request for that signing entity and CLA Group, and the refresh job voids their envelopes at DocuSign, so none can be signed later. An envelope that was completed before it was voided creates nothing: its request is closed, and the person who started it sees that the company already has a CCLA.
- **The signed PDF.** The transaction that creates the signature or the CCLA marks its PDF as pending. The refresh job downloads each pending PDF from DocuSign and stores it, and tries again until the file is in the bucket, also when the request was completed long ago. A signature is valid from the moment it is created. Until its PDF is stored, the download route answers that the document is not ready yet.
- **Forward only.** An envelope moves from sent to completed, declined or voided. A request that is completed is never changed by a later status.
- **Limits.** Each caller can start a limited number of signing requests in a period. An open envelope is used again, and none is created when the same agreement is already signed: the person's ICLA, or that signing entity's CCLA, for that CLA Group. So a caller cannot create envelopes without end.
- **A new CCLA.** Any signed-in user can start the request, for a company that is a `b2b_org`. The sanctions check on the company and the limits above apply. Today's designee role is not carried over: a person takes it by asking, so it says who asked, not that the person speaks for the company. The control is the signatory: nothing exists until the company's signatory has signed, and the standard CLA texts name the first CLA Manager in the document that is signed. The person who started the request becomes the first CLA Manager, in the same transaction that creates the CCLA. Until then the request gives no permission. No role is handed to anyone else: a person who should be the first CLA Manager starts the request, or is added as a CLA Manager after the CCLA is signed.
- **Asking someone else to start it.** A contributor who is not the right person can hand the request over, as today: today's route for it was called about 200 times from April to December 2026. The contributor names a person by name and e-mail address, or asks the administrators of the company. The service sends them an invitation by e-mail, with a link to start the CCLA for that company and CLA Group. The invitation gives no role and no permission, because any signed-in user can start the request. The answer never holds the names or addresses of the administrators, and each caller can send a limited number of invitations in a period. The administrators are the people the member service lists as administrators of the company.

### Acknowledgements

An employee's acknowledgement has no DocuSign step and no signing request row. It is written in one transaction, in two ways, as today:

- **By the contributor.** `POST /cla/me/signing_requests` for an acknowledgement. The service checks that the company has an approved CCLA for the CLA Group and that its approval list covers the caller, and writes the acknowledgement at once.
- **Automatically.** The CLA Managers of a CCLA can switch this on. Then every change of the approval list, and switching the option on, writes the acknowledgement of each person that an entry names by e-mail address or by GitHub or GitLab username. The person's contributor record is created when there is none. For a username the service asks GitHub or GitLab for the account that holds it and stores the account id, so the acknowledgement belongs to the account and not to a name. A name that no account holds writes nothing. Entries for a domain or an organization name no person and create nothing. 453 of the 3,218 approved CCLAs use this today.

Both are writes behind a guard: the caller's own route, or `manager` on the CCLA. A new acknowledgement is published like any other: `ccla`, and `signer` when the person's LF username is known. The open pull requests of that person then run again.

### Import from today's system

```mermaid
sequenceDiagram
    autonumber
    participant J as Import job
    participant D as DynamoDB and S3 (today's system)
    participant M as v1 mapping lookup
    participant PG as Postgres
    participant S as S3 bucket
    participant R as Reconcile job

    J->>D: Read every table, read only
    J->>M: Salesforce project id to v2 project uid
    J->>PG: Write rows by their ids, in batches
    J->>D: Read the signed PDFs
    J->>S: Copy the PDFs
    J->>PG: Record rows that cannot be imported
    R->>PG: Compute the relations and index records of every object
    R-->>R: Publish them through the outbox
```

- **One direction.** Data moves from DynamoDB to Postgres. Nothing is written back, and nothing is written to both.
- **Safe to run again.** A row keeps the id it has today. A row without an id gets one computed from its natural key. A second run writes the same rows with the same ids.
- **Rows removed in today's system.** The last import, the one the switch depends on, loads into emptied tables. So a row that was removed in DynamoDB after an earlier run is not carried over, and neither is the test data the new service wrote before the switch. The record of published objects is kept. After the last import the reconcile job sends a delete for every published object that has no row any more, so OpenFGA and the search index match Postgres. A PDF in the bucket that no row refers to is removed.
- **One writer at a time.** Until the switch, the import job is the only writer of imported data in Postgres, so an import can never overwrite a newer value. The last import runs after every writer of today's system is stopped, so it cannot miss a change. After the switch the import job cannot run: it checks a marker that the switch sets.
- **Open envelopes.** A signing that is not finished is not carried over. After signing is stopped and before the other writers are, DocuSign is asked for the status of every envelope that today's system shows as unfinished. One that was completed is recorded by today's system first, so the last import carries it. Every other one is voided, so none can be signed later with no system to record it. The person starts again in the new service.
- **Legacy ids.** A Salesforce project id is used only to find the v2 project uid. It is kept in a `legacy_` column for the import and never appears in the API.
- **Permissions and search.** The types are in the platform's model before the first import. After an import, the reconcile job publishes the relations and index records of the imported rows.

### Today's system and the new service side by side

| | Before the switch | At the switch | After the switch |
|---|---|---|---|
| Who writes | Only today's system (DynamoDB). The new service holds imported copies and test data | Today's system stops writing; the last import runs | Only the new service (Postgres) |
| Self Serve | Calls today's API | A feature flag moves its CLA calls to the gateway | Calls the gateway |
| GitHub App webhooks | Sent to today's system. A second GitHub App, installed only on a test organization, sends to the new service | The webhook address of the App is changed | Sent to the new service |
| GitLab webhooks | Sent to today's system | A job changes the address of each existing hook | Sent to the new service |
| GitLab group tokens | Held and refreshed by today's system | The import does not carry them. Today's refresh job is stopped, then the tokens of the 5 connected groups are handed over once and stored with the service's key. A group whose token cannot be handed over is connected again by its owner | Held and refreshed only by the new service |
| GitHub and GitLab login | Through today's system, with EasyCLA's OAuth App at GitHub and its application at GitLab | The same two are kept. Self Serve's callback address is added to each, and each gets a new secret that only the new service holds | Today's callback addresses and secrets are removed |
| DocuSign callbacks | Sent to today's system | Every unfinished envelope is checked at DocuSign before the last import: a completed one is recorded, the others are voided. New envelopes carry the new address | Sent to the new service. No envelope of today's system is open any more, so nothing is forwarded |
| Gerrit login check | Calls today's API | The Auth0 action is released with the new address | Calls the gateway |
| Links in old pull requests and e-mails | Open today's pages | | Today's hosts redirect browsers to Self Serve |

The two systems share no database and no queue, and they are never both the place where data changes. Today's system runs in the EasyCLA AWS accounts, the new service in the platform's cluster. The only connection between them is the import job's read-only role, which is removed after the switch.

After the switch the new service catches up on what happened during the window. Each step is safe to repeat:

| Step | Why it cannot go wrong twice |
|---|---|
| GitHub delivers the window's events again | Events are unique by delivery id, and every check is computed from the current state |
| Open GitLab merge requests are checked again | The check is computed from the current state |
| DocuSign is asked for every open envelope | A result is applied once, under a lock, and only forward |

## Data held

| Data | Where | Sensitive | Notes |
|---|---|---|---|
| CLA Groups, their projects, CLA document versions, CLA Maintainers | Postgres | Personal data: the LF usernames of the CLA Maintainers | |
| Connected GitHub organizations, GitLab groups, Gerrit instances, repositories | Postgres | The GitLab group OAuth tokens | The tokens are encrypted by the service before they are stored |
| Contributor records: LF username, proven GitHub and GitLab account ids, e-mail addresses | Postgres | Personal data | See below |
| Signing entities: the name a company signs under, its `b2b_org` uid, its sanctions status | Postgres | No | Not a company profile. One `b2b_org` can have several |
| CCLAs, CLA Managers, approval lists, requests to become a CLA Manager | Postgres | Personal data (names, e-mail addresses, domains) | |
| Signatures and the identity recorded at signing | Postgres | Personal data | A signature is a legal record |
| Signing requests | Postgres | Personal data | Not imported. Starts empty |
| Activity log: who changed what | Postgres | Personal data | Written in the same transaction as the change |
| Stored webhook events | Postgres | Commit authors' names and e-mail addresses | Removed after a retention period |
| Outbox rows and the record of published objects | Postgres | No | The record lists every object the service has published. A removed object stays in it for two days, marked as removed, so its delete can be sent again |
| Signed PDFs and CLA document PDFs | S3, private bucket | Personal data, signatures | Read only through the service. The only copy of a signed document outside DocuSign |
| The search records of `ccla` and `cla_signature` | The platform's search index | Personal data: a signer's name and e-mail address | Readable only with `auditor` on the object. Rebuilt from Postgres |

Why the service keeps contributor records: the check on a pull request must decide, with no user present, whether a commit author is covered. The author is known only by a GitHub or GitLab account id or by an e-mail address. So the service keeps, for each person who signed, started to sign or got an automatic acknowledgement, the proven accounts and the e-mail addresses. It is not a user profile. The service keeps what a signature records, the name and the e-mail address at signing, because they are part of the legal record, and what a CLA Manager entered on an approval list. Other names and profile data come from the auth service when they are shown.

- **Not stored:** LF access, ID or refresh tokens; GitHub and GitLab user tokens from a login; webhook secrets, provider keys and client secrets (they are in the secret store).
- **User key.** The LF username, which is the principal in the gateway JWT. A contributor imported without one gets it on `PUT /cla/me`: the service attaches the caller's username to an imported record that carries one of the caller's proven GitHub or GitLab accounts. A record with no account, only an e-mail address, is attached when the caller's LF account holds that address as verified. A record that has an account is never attached by an e-mail address: the username makes the record, with the accounts on it, the person's own, and an address does not prove an account. A login name alone attaches nothing, because the name can belong to another person by now. The acknowledgements imported with only a GitHub login name stay without a username: the person acknowledges again when they next contribute, and attaching the old record is a support request. Self Serve sends it when a person opens My CLAs, and never in an impersonated session. The records appear in the list once the `signer` grant is applied, shortly after.
- **Deletion.** A signature is never deleted through the API. It can be invalidated, with a reason, and stays as a record. Removing a CLA Manager or a CLA Maintainer removes that person's relation. An approval list entry and a repository have no relation and no index record of their own: removing one changes the service's data, and the acknowledgements that the entry covered are indexed again.
- **Backfill.** The import, once. Relations and index records are rebuilt by the reconcile job.
- **Provisioning.** The database is on the platform's shared Postgres instance, with common platform backup and retention. The database, the bucket and the IAM roles are provisioned with the platform's infrastructure code.

## What the service owns / does not own

| Owns | Source of truth | Can be rebuilt |
|---|---|---|
| CLA Groups, CCLAs, signatures and all the data in the table above | Postgres | No. It is the origin |
| Signed PDFs | The S3 bucket | No |
| The OpenFGA tuples of `cla_group`, `ccla` and `cla_signature` | Postgres | Yes, by the reconcile job |
| The index records of `cla_group`, `ccla` and `cla_signature` | Postgres | Yes, by the reconcile job |
| Its RuleSet, its e-mail templates, its webhook routes | This repository | |

| Does not own | Owner |
|---|---|
| Projects and their Manage and View roles | Project service |
| Organizations (`b2b_org`) and roles on them | Member service |
| Users, their profiles and their linked accounts | Auth0 and the auth service |
| The authorization model and its enforcement | The platform chart and the API gateway |
| Lists and search | Query service |
| E-mail delivery | E-mail service |
| Sanctions decisions | Sanctions Screening Service |
| Screens, sessions and user tokens | Self Serve |

## Platform capabilities

| Capability | Used | How |
|---|---|---|
| Gateway authorization (Heimdall and OpenFGA) | Yes | Every route that acts on an object |
| Query service | Yes | Every collection of the three types, My CLAs included. Not for the lists inside one object, which are not indexed types, and not for activity, which stays in the service (see Routes and their guards) |
| E-mail service | Yes | All e-mail. No direct sending |
| Object storage standard | Yes | One private bucket, no presigned links, no CDN. Files are served through the service, after the gateway's check. There is no upload route: the files come from DocuSign and DocRaptor |
| Auth service lookups | Yes | Usernames and linked accounts. No local copy of profiles |
| LFX secrets management | Yes | Every secret |
| v1 services | No | None is called. Legacy ids are used only by the import |
