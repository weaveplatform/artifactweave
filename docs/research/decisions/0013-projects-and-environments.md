# 0013: Projects and environments

Status: Proposed

Implementation status (2026-12-15): **implemented in P11 (Done 2026-11-23)** ([build status](../../implementation/plan.md#build-status)). Project roles, membership, sharing and storage accounting are available. Project-scoped remotes are implemented in P19a ([record](../../implementation/p19a-qualification.md)).

Checked against: Artifactory 7.161.32

Project-aware sharing introduction checked separately against 7.173.4 SaaS and
7.173.8 self-managed; see the [current contract audit](../project-scoped-remotes-contract-audit.md).

## Context

JFrog projects group repositories, members and roles under a key that prefixes resource
names, with storage quotas and project-scoped admin privileges. Environments (`DEV` and
`PROD` built in, plus custom ones) tag repositories and are mandatory when a repository is
assigned to a project. The `jfrog/project` Terraform provider manages all of it and polls
repository configuration after an attach until it reflects the project.

## Decision

The design for projects, roles, membership, repository attach and share, and environments
follows [07-webhooks-retention-projects](../07-webhooks-retention-projects.md): key
constraints (`^[a-z][a-z0-9-]{1,31}$`, immutable), `admin_privileges`, `soft_limit`,
`storage_quota_bytes` and `storage_quota_email_notification`, the predefined roles,
custom roles with the project action vocabulary, and the `<project_key>-` prefix rule for
repositories created inside a project. Attaching a repository updates its configuration
synchronously so a following read shows `projectKey`. Each project gets its
`<project_key>-build-info` repository. Storage usage is accounted per project and the
quota warns and blocks at the documented thresholds.

Global and project environments live in the Access API with the documented endpoints;
a repository's `environments` field follows Artifactory's project rule.

- **Outside a project** (no `projectKey`), a repository keeps the `environments` it is given.
  Captured on JFrog 7.184.0, which replaces the first form of this rule (ignored, none
  stored), taken from two documents the capture contradicts:
  - A create, an update and a read of a local, a remote and a virtual repository store and
    return the list, several names included.
  - Only a global environment can be named: DEV, PROD or a custom global one. Another name,
    a project's own environment and an empty name answer 400
    `Undefined environment '<name>' in the project 'default'` and write nothing.
  - No list and an empty list store none: there is no DEV default outside a project. An
    update without the member keeps the stored list, and an update with an empty list clears
    it.
  - Attaching the repository to a project keeps its environments.
  - Deleting a global environment such a repository names is refused, and renaming one
    renames it in the repository.
  - These environments say where a release bundle of no project is promoted to
    ([research 47](../47-release-lifecycle.md#promotion)). They give nobody a permission: a
    project's roles apply inside the project, and a repository of no project that is shared
    with a project is matched by that project's roles as one without environments **[I]**.
  - Leaving a project by a detach keeps the global environments, as captured on 7.184.0 for
    a local, a remote and a virtual repository, and drops the project's own, which name
    nothing outside the project. JFrog shows an internal name in their place, a fault that
    is not copied. An update that clears `projectKey` does the same here; on 7.184.0 it
    answers 200 and changes nothing.
  - Moving to another project by an attach with `force` does the same with the old project's
    own environments and keeps the global ones, as captured on 7.184.0. JFrog shows an
    internal name here too, which is not copied. A repository that only had the old
    project's own gets `DEV`, the default on assignment **[I]**.
  - An update or a `config apply` that moves a repository straight to another project drops
    nothing: while its environments still name one of the old project's own, the answer is 400
    `Undefined environment '<name>' in the project '<key>'` and nothing is written. Name the
    new environments in the same update, or attach with `force`. JFrog was not observed for an
    update with such an environment **[I]**.
  - Repositories stored before this rule have none, so nothing is migrated.
- **Deleting a project** that repositories belong to is refused, as captured on JFrog 7.184.0
  ([#2879](https://github.com/weaveplatform/artifactweave/issues/2879)): 400 `BAD_REQUEST`
  `Project containing resources can't be removed: [repo/<key>, repo/<key>]`, the keys of every
  class in alphabetical order. Nothing changes: the project, its members and environments, and
  the repositories' owner, environments and shares stay. Detach, move or delete them first. A
  detached repository keeps its shares, its files and its global environments.
  - The project's build-info and release bundle repositories never stop the delete and are not
    named, with or without builds and bundles in them. They stay with their files, in no
    project and with no environments, `DEV` included. These are the two the server keeps for
    the project: `<project>-build-info` of type `buildinfo` and `<project>-release-bundles-v2`
    of type `releasebundles`. Release bundles v1 have no repository of a project. One moved in
    from another project is an ordinary one: it stops the delete and is named. So is one that a
    user created with either type under another key, which JFrog does not let a user create.
  - A repository another project shares with this one does not belong to it and does not count.
  - The decision and the deletion are one transaction under the guard an attach takes too, so a
    repository cannot join a project while it goes.
  - Two deletions are not refused **[I]**. One arrives from the instance that projects are
    synchronised from ([0025](0025-platform-federation-and-topology.md)): it has happened there
    already, the repositories here are unknown to it, and a refusal would hold up the
    synchronisation. The other is the repair at each start of the server, for a repository
    whose project no longer exists. Both release every repository of the project: an ordinary
    one as a detach does, the two the server keeps for it as above. A start logs one line
    for each. A configuration descriptor and `config apply` hold no projects and delete none.
- **Answers kept on purpose**, where JFrog 7.184.0 was seen to do something else
  ([#2879](https://github.com/weaveplatform/artifactweave/issues/2879)):
  - An update with an empty `projectKey` takes the repository out of its project. JFrog answers
    200 and changes nothing, which tells the caller something that did not happen.
  - An update with another project's `projectKey` keeps both `DEV` and `PROD`. JFrog drops
    `PROD` and keeps only `DEV`, although both are global and mean the same in either project.
  - A repository that was taken out of a project is attached again without `force`. JFrog
    answers 409, even for its old project. `force` protects an owner, and it has none left.
- **In a project:**
  - An empty list becomes `["DEV"]`, Artifactory's default on assignment. `repo.Validate`
    therefore no longer requires the list when `projectKey` is set.
  - Every entry must be DEV, PROD, a global environment, or one of the project's own
    environments. Project environments are named `<projectKey>-<name>`: the key, not the
    project's name, with the whole name at most 32 characters
    (terraform-provider-project, `resource_project_environment.go`).
- **Case and spelling:** names compare without regard to case and are stored in the
  environment's own spelling, so rename and delete find every repository that uses one.
  JFrog compares with regard to case, at least outside a project, where `dev` is refused
  with the 400 above: the rule here stays one rule for both **[I]**.
- **Where it applies:** create, update, the batch endpoints and the descriptor, all through
  `repos.CheckEnvironments`.
- **Unknown names:** an unknown entry answers 400 and writes nothing. The message,
  "Undefined environment 'X' in the project 'P'", is the one captured from JFrog
  ([research 47](../47-release-lifecycle.md#stages-and-lifecycle)); outside a project `P` is
  `default`.

**Global roles and environments** (`/access/api/v1/roles`, `/access/api/v1/environments`,
issue #77, `internal/access/core/roles`):
- **Built-ins:** their defaults are defined in code (`model.BuiltinGlobalRoles`
  in `internal/access/core/model`, `api.BuiltinEnvironments` in `internal/access/api`).
  - The roles are "Project Admin" (`ADMIN`, the whole global vocabulary on DEV and PROD)
    and Developer, Contributor, Viewer, Release Manager and Security Manager
    (`PREDEFINED`). Application Admin and ML roles are not implemented. P25 owns
    application roles and P32 owns ML roles, including their action vocabulary and
    authorization behavior, using P11's shared project-role foundation
    ([capability roadmap](../../implementation/capability-roadmap.md)).
  - **Editable predefined roles** (issue #100), as JFrog documents
    (`manage-global-roles`, `assign-environments-to-global-and-project-roles`):
    - PUT may change a `PREDEFINED` role's actions and environments. The change is
      stored as a role row of the same name and laid over the defaults; the built-in
      description stays.
    - Renaming, deleting or changing the type of any built-in role answers 400, as does
      any change to Project Admin.
  - **Default action sets:**
    - Developer's default is JFrog's one published example (`manage-project-roles`):
      Read and Write in DEV and PROD, expanded through the Basic actions' documented
      bundles.
    - JFrog documents the other predefined roles' defaults only in its UI, so those are
      chosen to match each role's documented purpose.
  - DEV and PROD can't be renamed or deleted.
- **Create-role response:** `POST /access/api/v1/roles` answers 201 with
  `{"code":"OK","message":"Role '<name>' created"}`, as JFrog's spec documents
  (`createglobalrole.json`). Our spec had drifted to "no body" and is corrected.
- **Names:** environment names are compared without regard to case, across global and
  project environments.
- **Limits:** 30 global environments, `DEV` and `PROD` among them, and 30 of its own in each
  project, which the global ones do not count towards. Both were counted on JFrog 7.184.0,
  where the next one is 400, though its API page still says 10
  ([#2879](https://github.com/weaveplatform/artifactweave/issues/2879)).
  `environments.global_limit` changes the first. The text of the refusal is artifactweave's.
- **Rename** updates roles, project assignments and repository configurations in one
  transaction.
- **Delete** refuses, with 400, DEV, PROD, and any environment a repository or a role still
  names. A project's role counts as a global one does, because it may name a global
  environment.
  - JFrog documents both refusals
    ([Delete a Custom Environment](https://docs.jfrog.com/administration/docs/delete-a-custom-environment)):
    "A custom environment cannot be deleted if any roles or repositories are assigned to
    it", and "The predefined DEV and PROD global environments cannot be deleted".
  - **To verify against a live Artifactory:** JFrog's spec lists only 204, 401, 403 and
    404 for this operation, so the status 400 and its texts are artifactweave's choice.
- **Custom global roles:**
  - At most 30, as JFrog allows. Stored changes to predefined roles don't count.
  - Actions are checked against the 25-value global vocabulary, and environments must
    exist.
  - Deleting a role removes it from every project membership; a membership left with no
    role is removed.
- **Reading a role for the permission evaluator:** `roles.Service.Role`, then
  `model.RoleActions`.

## Rationale

Projects are how multi-team Artifactory instances are organised and what the Terraform
modules in those organisations already declare; without them the `jfrog/project`
provider is unusable and the `projectKey` fields on repositories mean nothing.

**Alternatives considered:**
- *Flat tenancy with naming conventions only*: no quotas, no project roles, provider
  incompatible.

## Storage accounting boundary (PRJ-04)

The [project creation guide](https://docs.jfrog.com/projects/docs/create-a-project)
defines quota over the total virtual size of assigned repositories and documents
the 75% warning and deployment refusal. Accounting uses owned logical content,
before CAS deduplication: live item rows, separately retained raw remote bodies
and virtual-owned transformed copies. Item-backed cache is counted through its
item; a standard share adds no receiving-project charge. [Cold storage](0024-cold-storage-tier.md) moves archived content out of the live item inventory.
The precise treatment of these internal representations is an **[I]** local
accounting decision, not a vendor runtime observation.

**[I]** a remote read whose optional cache publication cannot fit a hard quota
uses the existing validated transient path. Its attempted metadata publication
rolls back, leaving usage and any previous retained copy unchanged; each caller
owns a separate transient body and repeats current authority checks. The first
validated admission attempt can require a second upstream exchange for the
owned response, as with an initially unknown no-store response. This does not
bypass cache-fill permissions, integrity checks or unrelated storage failures.
Successful reads do not mark a healthy upstream as failed because local cache
capacity was refused. Soft/unlimited projects retain ordinary cache behavior.
Virtual Maven POM cleanup applies the same optional-retention rule: cleaned
bytes can be served with their transformed checksums without a stored virtual
copy when quota refuses it. Existing source delivery checks and successful-use
callbacks still apply; unrelated transformation/storage failures keep their
existing answers. The transient POM's modification date uses its source's
stable date (or remains unknown), preserving date-based validators without
inventing a fresh creation time for each request.

Actual deltas settle for the complete metadata transaction before event/lease
publication fences. This admits net-zero moves above a lowered quota and rolls
back refused ownership transfers with their counters. Quota/email edits settle
zero bytes, so warning enablement and threshold rearming do not await another
upload. Durable warnings retain a project incarnation and occurrence identity;
SMTP delivery cannot promise exactly once after acknowledgement loss.

Refusals carry no owner names, usage totals or authentication challenge, in the
route's envelope. Under Artifactory's envelope a refusal answers 7.x's `413`
`Project storage quota exceeded. If you require more storage, contact your
Platform Admin.` In the 7.161.26 sources (SHA-256 `b867422f…`),
`RepositoryServiceImpl.assertStorageQuota` runs
`ProjectsService.assertProjectStorageQuota` on every deploy, right after the
global `quotaConfig` check that answers 413 too; for a hard limit
`ProjectsUtils.handleStatusUpdateByQuotaLimitType` sets `PROJ_LIMIT_MSG` with
`SC_REQUEST_TOO_LONG`, and `UploadServiceImpl` sends that status and message
back ([#1881](https://github.com/weaveplatform/artifactweave/issues/1881)).
7.x checks copy, move and build promotion too: `RepoPathMover` asks
`projectStorageQuotaDenied`, whose `StorageQuotaMoveCopyValidator` counts the
file's size, skips a target that is `auto-trashcan` or the source repository,
and records the same 413 and message, and `BuildPromotionService` checks
through `BuildRepoGateway.assertStorageQuota` (#2495). artifactweave refuses on
the committed delta, so a copy, a move and a promotion give that 413 and message
in Artifactory's envelope. A checksum deploy, a trash restore and a repository's
move into another project (`POST /api/repositories/{key}` with a new
`projectKey`) can be refused where 7.x, which counts a deploy's
`Content-Length`, might not; they give the same 413 and message **[I]**. A trash
restore targets the original repository, not `auto-trashcan`, so the copy and
move validator plausibly applies to it too. Every other envelope keeps `403`
and `project storage quota exceeded` **[I]**, among them the Access attach route
(`FORBIDDEN`), Docker (`DENIED`) and pub (`FORBIDDEN`): 7.x's Access server and
its Docker, pub and other package handlers are not in its open sources, and no
documentation, release note or KB article gives their answer. The error keeps
its 403 fields, which read paths classify, and names the Artifactory answer as
an override for that envelope (`apierror.Error.ByProfile`).
The [mail-server guide](https://docs.jfrog.com/administration/docs/mail-server-configuration)
identifies project quota notifications as a mail-server use case. PRJ-04 supplies
its narrow configuration/delivery path; P12 CFG-07 (#1831) delivers full `mailServer`
descriptor administration over the same delivery path.

The worker resolves current enabled project administrators, including current
group membership, under the project administration guard. It repeats the
project lifetime, warning nonce, current notification condition, recipient,
mail configuration and work-lease checks before SMTP DATA, with no metadata
transaction held during SMTP. Removed recipients and deleted/recreated projects
cannot reuse a queued warning. The remaining external race after that final
check cannot be made atomic with SMTP.

**[I]** delivery choices: missing/disabled mail transport follows the existing
queue retry/parking policy; obsolete warnings and occurrences without a current
deliverable project administrator are suppressed. An absent sender uses
`artifactweave@localhost`. Message wording reports the immutable transition's
logical bytes and quota, with a stable Message-ID and enqueue-time Date. TLS
certificates are verified; SMTP PLAIN authentication follows the standard
library's requirement for encryption except on localhost. These are local
delivery choices, not captured vendor notification text or SMTP observations.

## Constraints

- Project-scoped tokens and roles are evaluated by the permission model
  ([0006](0006-authorization-native-permission-model.md)).
- Project admins may create and delete repositories only within their granular privileges.

## Project-scoped remote source boundary (#614)

**Implemented (P19a, [#487](https://github.com/weaveplatform/artifactweave/issues/487), 2026-12-17).** The runtime edges no source settles keep an **[I]** mark in the [design](../../implementation/project-remote-sources.md#answers-no-source-settles); they need no #216 entry.
**Phase allocation (2026-11-19):** P11 owns documented project lifecycle, current
role authorization, environments, attachment, standard sharing and quotas. The
project-aware connection feature #487 belongs to P19a, with its full native/revocation
matrix. Merged private authority and role services
remain credited P11 foundations; standard readOnly sharing is not the missing mode.

The [project remote source design](../../implementation/project-remote-sources.md)
defines the P9 source extension and P19a completion cases for
[#487](https://github.com/weaveplatform/artifactweave/issues/487). HTTP and same-platform
project sources have distinct identities; an internal connection carries the initiating
subject and receiving project instead of an administrator's loopback credential. Source
incarnations and generations fence cache reuse and publication, while current share and
caller permissions gate every response, including explicit cache reads after unsharing.

The [2026-11-19 audit](../project-scoped-remotes-contract-audit.md) supersedes the older
release and discovery-schema gaps. It distinguishes supported all-project sharing from
the restricted All Projects connection context. The sharing-mode wire contract is the
`mode` parameter of the 2026-12-01 definitions; a read-only permission ceiling is not that
mode. P19a implements sharing-mode administration, `projectScopedReadUpstream`,
`upstreamRepoKey`, `upstreamProjectKey`, `connectableRepos`, `projectScopedConsumers`,
authorization and native acceptance (npm, Maven, generic; Docker at service level), with
**[I]** validation, cache and race decisions and no live observation. A project-scoped
remote needs no URL; every other remote still does.

## Verification

- Key validation and prefix tests.
- Attach, share and unshare tests including the synchronous `projectKey` read.
- `jfrog/project` provider resources in the Terraform acceptance fixture.

## References

- [07-webhooks-retention-projects](../07-webhooks-retention-projects.md), projects section
- <https://docs.jfrog.com/projects/reference/llms.txt>
