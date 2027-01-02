# 45: SCIM 2.0 provisioning (P22)

Audit date: **2026-12-23**. Local baseline: **7e990a1b6fcc9dc86c72b95db07969727b7d2043**
(the backlog was drafted at 580c14ca; the SCIM operations, their four schemas and the two
placeholder packages did not change between the two). Checked against: the JFrog
documentation pages, the pinned Terraform provider source, RFC 7643, RFC 7644 and the
Okta and Microsoft pages listed in [Sources](#sources), as served on the audit date.

This is contract research. It types the SCIM schemas of the Access specification and
changes no handler: the sixteen operations still answer 501. Every fact carries one of
these labels:

- **Vendor**: JFrog documentation, release notes or an identified Jira.
- **Client**: the pinned Terraform provider's source, or Okta's or Microsoft's published
  SCIM request documentation.
- **RFC**: RFC 7643 or RFC 7644, by section. An RFC fact says what the standard requires,
  not what 7.x does.
- **Captured**: a request and response recorded from a running Artifactory. This page
  holds none; see [Open facts versus decisions](#open-facts-versus-decisions).
- **Choice**: an artifactweave decision, written **[I]** in prose: 7.x does not settle it.
  Each cites an owner decision or a P22 ruling of the
  [P22 baseline](https://github.com/weaveplatform/artifactweave/issues/2679).
- **Owner**: a question only the maintainer can settle. No row is left in this class.

Settled questions are numbered SR-01 to SR-25 and collected in the
[decision register](#decision-register). The implementing tickets are
[SCIM-02](https://github.com/weaveplatform/artifactweave/issues/2685) (discovery,
authorization, media type and error body),
[SCIM-03](https://github.com/weaveplatform/artifactweave/issues/2686) (the filter and
PATCH engine), [SCIM-04](https://github.com/weaveplatform/artifactweave/issues/2687)
(users) and [SCIM-05](https://github.com/weaveplatform/artifactweave/issues/2688)
(groups). A rule of P22 is cited as "P22 ruling R16", because
[research 05](05-platform-identity-and-security-apis.md) already cites P21's rulings R16
and R18 on other subjects.

## Scope and starting point

At the baseline the Access specification (`api/src/access/paths-platform-config.yaml`)
declares sixteen operations under `/api/v1/scim/v2`, which the server URL prefixes with
`/access`: six for Users, six for Groups and four for discovery
(`ServiceProviderConfig`, `ResourceTypes`, `Schemas`, `Schemas/{schemaId}`). All are
tagged `scim` and `stub`, tiered `x-tier: stub`, and answer 501 from the generated
stubs. The specification held four SCIM component schemas. Three list responses named a
few fields; the fourth, `ScimResource`, was a free-form object that served as the
request body or the success answer of eleven operations through seventeen references.
No operation declared a 403, and every 400, 401, 404, 409 and 501 referenced the Access
`ErrorResponse`. Success answers are `application/scim+json`, except the two Schemas
reads, which declare `application/json`. Reads are classed `safe` and `ordinary`, writes
`natural` (named by the path's user or group name, or by the body's `userName` or
`displayName`) and `expensive`; the two resource lists declare `offset` paging by
`startIndex` and `count` with a `link` next pointer, and `ResourceTypes` and `Schemas`
declare `complete`.

The identity model the operations will read and write is
`internal/access/core/model/principal.go`. A `User` has a folded `Name`, one `Email`, a
`Realm`, a `Status` of `invited`, `enabled`, `disabled` or `locked`, its `Groups`, and
`InternalPasswordDisabled`, and an `ExternalID` since #2880. A `Group` has a
`Name`, a `Description`, an `ExternalID`, `Members`, `AutoJoin` and `AdminPrivileges`.
`internal/kernel/page.go` holds the page values every list uses: a default of 100 and a
maximum of 1000. `internal/access/core/scim` and `internal/access/adapters/http/scim`
are placeholders.

Before this page the repository's account of SCIM was three rows of
[research 05](05-platform-identity-and-security-apis.md#roles-environments-oidc-scim-external-auth-config),
one row each in [research 08](08-terraform-providers.md) and
[research 15](15-data-model.md), the sixteen generated rows of
[research 14](14-data-model-inventory.md), and the user-name case rule. P21's
[research 44](44-external-identity-sessions-mfa.md) settled three things this page
builds on: an external sign-in links to a stored user by folded user name only, never by
email (XR-04); every removal of a user other than a failed sign-in is SCIM's (XR-06);
and a disabled user is refused after the provider answers (XR-07).

This ticket replaces `ScimResource` with typed schemas (`ScimUser`, `ScimGroup`,
`ScimPatchRequest`, `ScimServiceProviderConfig`, `ScimResourceType`, `ScimSchema`,
`ScimSchemaListResponse`, `ScimError`, and the helper `ScimSchemaAttribute` that
`ScimSchema` nests) and declares a 403 on each operation. It changes no class: SR-13 and
SR-19 confirm the declared ones.

## Sources

Every page was read on 2026-12-23. JFrog's descriptions are proprietary
([decision 0001](decisions/0001-mirror-the-jfrog-api-surface.md)): they are quoted by the
phrase a row depends on and never copied.

| Label | Source | Used for |
|---|---|---|
| Vendor | <https://docs.jfrog.com/administration/docs/scim> | First version, verified providers, user-name case, the rename limits, the token scope, the base path |
| Vendor | <https://docs.jfrog.com/administration/reference/getscimusers.md>, <https://docs.jfrog.com/administration/reference/createscimuser.md>, <https://docs.jfrog.com/administration/reference/getscimuserbyusername.md>, <https://docs.jfrog.com/administration/reference/updatescimuser.md>, <https://docs.jfrog.com/administration/reference/patchscimuser.md>, <https://docs.jfrog.com/administration/reference/deletescimuser.md> | The six user operations: scope, parameters, status codes, the list example |
| Vendor | <https://docs.jfrog.com/administration/reference/getscimgroups.md>, <https://docs.jfrog.com/administration/reference/createscimgroup.md>, <https://docs.jfrog.com/administration/reference/getscimgroupbyname.md>, <https://docs.jfrog.com/administration/reference/updatescimgroup.md>, <https://docs.jfrog.com/administration/reference/patchscimgroup.md>, <https://docs.jfrog.com/administration/reference/deletescimgroup.md> | The six group operations |
| Vendor | <https://docs.jfrog.com/administration/reference/getscimserviceproviderconfig.md>, <https://docs.jfrog.com/administration/reference/getscimresourcetypes.md>, <https://docs.jfrog.com/administration/reference/getscimschemas.md>, <https://docs.jfrog.com/administration/reference/getscimschemabyid.md> | The four discovery operations: scope, availability, media types |
| Client | <https://github.com/jfrog/terraform-provider-platform/blob/1dd3a35263a3c7e42fde86c0f14c55acc6b4b7f3/pkg/platform/resource_scim_user.go> (v2.2.11, commit 1dd3a352) | `platform_scim_user`: its calls, bodies and decoded fields, and the error body it decodes |
| Client | <https://github.com/jfrog/terraform-provider-platform/blob/1dd3a35263a3c7e42fde86c0f14c55acc6b4b7f3/pkg/platform/resource_scim_group.go> (v2.2.11, commit 1dd3a352) | `platform_scim_group` |
| Client | <https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/> (Okta, "SCIM 2.0 protocol reference"; the older address <https://developer.okta.com/docs/reference/scim/scim-20/> now points to it) | Every Okta request |
| Client | <https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups> (Microsoft, "Develop and plan provisioning for a SCIM endpoint in Microsoft Entra ID") | Every Entra request, and Entra's requirements of an endpoint |
| Client | <https://learn.microsoft.com/en-us/entra/identity/app-provisioning/application-provisioning-config-problem-scim-compatibility> (Microsoft, known issues and the `aadOptscim062020` flag) | The forms Entra sends without the compliance flag |
| RFC | <https://www.rfc-editor.org/rfc/rfc7643.txt>: §2.1, §2.2, §3.1, §4.1, §4.2, §5, §6, §7 | Attribute names, common attributes, User, Group, discovery schemas |
| RFC | <https://www.rfc-editor.org/rfc/rfc7644.txt>: §3.1, §3.3, §3.4.2, §3.5.1, §3.5.2, §3.6, §3.7.4, §3.12, §4 | Media type, create, list and filter, PUT, PATCH, DELETE, the error body, discovery |

Repository files read: `api/src/access/paths-platform-config.yaml`,
`internal/access/core/model/principal.go`, `internal/access/core/identity/identity.go`,
`internal/access/core/identity/access.go`, `internal/kernel/page.go`,
`internal/platform/httpkit/middleware/middleware.go` and
[decision 0043](decisions/0043-api-reliability.md).

## Authentication, scopes and media types

**Versions and providers (SR-01).** SCIM needs "JFrog Platform 7.17.0 (and above)", and
JFrog "used Okta and Azure Active Directory (AD) to verify this capability" **(Vendor,
SCIM page)**. The twelve user and group reference pages name no version; each of the
four discovery pages reads "Availability: Artifactory 7.127.0+" **(Vendor)**. Both
provider recipes on the SCIM page give the base address
`https://<Artifactory_URL>/access/api/v1/scim/v2` **(Vendor)**.

**Authorization (SR-02).** Each reference page states its rule in one sentence:
"Requires admin privileges or a scoped token with the `system:identities:r` scope", with
`:w` or `:d` in place of `:r` **(Vendor)**.

| Operation | Method and path | Scope, or an administrator |
|---|---|---|
| `getScimUsers` | GET `/Users` | `system:identities:r` |
| `createScimUser` | POST `/Users` | `system:identities:w` |
| `getScimUserByUsername` | GET `/Users/{username}` | `system:identities:r` |
| `updateScimUser` | PUT `/Users/{username}` | `system:identities:w` |
| `patchScimUser` | PATCH `/Users/{username}` | `system:identities:w` |
| `deleteScimUser` | DELETE `/Users/{username}` | `system:identities:d` |
| `getScimGroups` | GET `/Groups` | `system:identities:r` |
| `createScimGroup` | POST `/Groups` | `system:identities:w` |
| `getScimGroupByName` | GET `/Groups/{groupName}` | `system:identities:r` |
| `updateScimGroup` | PUT `/Groups/{groupName}` | `system:identities:w` |
| `patchScimGroup` | PATCH `/Groups/{groupName}` | `system:identities:w` |
| `deleteScimGroup` | DELETE `/Groups/{groupName}` | `system:identities:d` |
| `getScimServiceProviderConfig` | GET `/ServiceProviderConfig` | `system:identities:r` |
| `getScimResourceTypes` | GET `/ResourceTypes` | `system:identities:r` |
| `getScimSchemas` | GET `/Schemas` | `system:identities:r` |
| `getScimSchemaById` | GET `/Schemas/{schemaId}` | `system:identities:r` |

The four discovery pages state `system:identities:r` themselves, so P22 ruling R16 is a
documented 7.x fact and not a choice **(Vendor)**. RFC 7644 §4 lets a server serve
discovery without authentication **(RFC)**; 7.x does not, and neither does this server.
The SCIM page gives the provisioning token the scope `system:identities:r,w,d`
**(Vendor)**, which settles the `:d` research 05's scope table did not list. No page
documents a switch that turns the SCIM routes on or off: access is by scope alone, which
is P22 ruling R1 **(Vendor, by the absence of any such setting on the pages read)**. The
one SCIM configuration key, `scim.sign_in_provider`, is
[LIFE-01a](https://github.com/weaveplatform/artifactweave/issues/2689)'s and gates
sign-in, not these routes. `TestUnitSCIMAuthority` proves the check
for each action and its recheck inside a write, `TestAccSCIMDiscoveryRefusals` the
refusals on the served routes, and `TestAccSCIMScopeTokenMinting` that only an
administrator gives the scope.

**Media types (SR-03).** A SCIM client sends `application/scim+json` and a server
should also accept `application/json` **(RFC 7644 §3.1)**. Both are accepted:
`middleware.NormalizeContentType`
(`internal/platform/httpkit/middleware/middleware.go`) rewrites any `+json` request type
to `application/json` before the generated binder runs, so this needs no code. Every
success answer with a body is `application/scim+json`, except the two Schemas reads,
whose reference pages declare `application/json` **(Vendor)**. Microsoft asks for
`application/scim+json` on every response **(Client)**, but states that schema
discovery "isn't currently supported on custom non-gallery SCIM application", so Entra
does not read the two exceptions against this server. The documented 7.x types stand;
what a live 7.x sends on the two Schemas reads is an open fact. Serving them is planned
(SCIM-02).

## Resource identity

**Identifiers (SR-05).** A user is addressed as `Users/{username}` and a group as
`Groups/{groupName}` **(Vendor, reference pages)**. The list examples show an `id` equal
to `userName` and to `displayName` **(Vendor)**, and the Terraform provider reads a user
at `Users/{id}` with its user name and a group at `Groups/{name}` with its `id`
**(Client, `resource_scim_user.go` § `Read`, `resource_scim_group.go` § `Read`)**. So
`id` is the name. "User names are case-insensitive" **(Vendor, SCIM page)**, and this
server stores them folded to lower case (research 05). A create answers the folded name
as both `id` and `userName`, whatever casing the request used, and a read, replace,
patch or delete by any casing of the name addresses the same user **[I]**. Entra stores
the `id` a create returns and addresses the resource by it afterwards **(Client)**, so
the folded name is the casing it keeps. A group's `id` is its name exactly as stored,
and a group name is matched exactly.

**`externalId`.** A user's `externalId` is stored in `model.User.ExternalID`, returned
when it is not empty and found by a filter that compares it exactly, as captured on
JFrog 7.184.0. This overturns P22 ruling R13, which had it accepted and ignored. JFrog
7.184.0 refuses a PATCH of it with 400; this server stores the value instead, because a
refusal would fail every other operation of the client's request. It need not be unique
**[I]**, no Access or legacy view shows it, and it identifies nobody (SR-37).

No 7.x page shows `externalId` on a user or a group: the user list
example carries `id`, `userName`, `active`, `emails`, `groups`, `schemas` and
`meta.resourceType` **(Vendor)**, and the provider decodes no such field **(Client)**.
A group's `externalId` is stored in
`model.Group.ExternalID` and returned when it is not empty **[I]**; the field predates
SCIM, and Entra reads back the value it sent **(Client)**.

**`meta`.** A resource's `meta` holds `resourceType` only (`User` or `Group`), as the
user example shows **(Vendor)**. `location`, `created`, `lastModified` and `version` are
not returned **[I]**: no 7.x page shows them, a group has no stored timestamps, and the
provider decodes `meta` as a map of strings, which one string member satisfies
**(Client)**. The group list example shows `"meta": null` beside a top-level
`resourceType` **(Vendor)**; that shape is not copied, since it contradicts the user
example and RFC 7643 §3.1, and what a live 7.x answers is an open fact.

**Renaming.** "Currently, you cannot rename a user" and "you cannot rename a group"
**(Vendor, SCIM page)**. A PUT or a PATCH whose `userName` folds to another name than
the path's, whose `displayName` differs from the path's group name, or whose `id`
differs likewise, answers 400 with `scimType` `mutability` **(RFC 7644 §3.5.2 names that
keyword for a change the attribute's mutability forbids; the status of 7.x is an open
fact)**. A PUT or a PATCH that names the same value changes nothing in the name and is
accepted, because Okta sends the group's `displayName` with every membership update
**(Client)**. The user rules are proved by
`TestAccSCIMUsersReplace` and `TestAccSCIMUsersReadAndList`; the group rules by
`TestAccSCIMGroupsReadAndList` and `TestAccSCIMGroupsReplaceKeepsOtherFields`.

## Users

**Attributes (SR-06).** The typed schema is `ScimUser`.

| Attribute | In a request | In a response | `model.User` field |
|---|---|---|---|
| `schemas` | accepted, not checked | `urn:ietf:params:scim:schemas:core:2.0:User` | none |
| `id` | accepted; compared with the path on PUT and PATCH (SR-05) | the folded name | `Name` |
| `userName` | required on create; compared with the path on PUT and PATCH | the folded name | `Name` |
| `active` | stored (SR-07) | false only for `disabled` | `Status` |
| `emails` | one address stored | one element, `value` and `primary: true` | `Email` |
| `groups` | ignored: read-only (RFC 7643 §4.1.2) | one `value` per group name | `Groups` |
| `meta` | ignored | `resourceType: User` | none |
| `password` | ignored and never stored (owner decision 40) | never returned | none |
| `externalId` | stored | returned when not empty | `ExternalID` |
| `name`, `displayName`, `nickName`, `profileUrl`, `title`, `userType`, `preferredLanguage`, `locale`, `timezone`, `phoneNumbers`, `ims`, `photos`, `addresses`, `entitlements`, `roles`, `x509Certificates` | ignored | not returned | none |
| any attribute under `urn:ietf:params:scim:schemas:extension:enterprise:2.0:User` | ignored | not returned | none |

The stored and returned attributes are the ones the 7.x list example shows **(Vendor)**
and the provider sends and decodes **(Client)**, and `externalId`. Every other attribute of RFC 7643 §4.1,
and the enterprise extension Entra sends, is accepted and ignored **[I]**: Okta sends
`name`, `displayName`, `locale`, `groups` and `password` on every create
**(Client)**, and the model stores none of them from there. Okta states that the password it sends
"acts as a placeholder" **(Client)**; it is dropped before anything is stored or logged
(owner decision 40). In a POST or PUT body an attribute this table does not name is
ignored as well. In a PATCH path or a filter, a name that is neither in this table nor
`meta` or `schemas` is refused (SR-13, SR-17).

`emails` holds one stored address. From a request the stored address is the `value` of
the element whose `type` is `work`, else of the element marked `primary`, else of the
first element **[I]**: both verified providers write the work address **(Client)**, and
Entra's default mapping patches `emails[type eq "work"].value`. A create without
`emails` answers 201 and stores a user without an address, as captured on JFrog 7.184.0;
an empty list is read as no `emails` **[I]**. `identity.Service.ProvisionUser` stores
such a user for SCIM alone: the Access and legacy user routes go on requiring an email.
A user whose email is empty is returned without `emails`, and is read, replaced, patched
and federated like any other; the notices sent by mail skip it. A chosen element without
a `value`, or with a blank one, answers 400 with `scimType` `invalidValue` **[I]**, on a
create and on an update. An update never clears a stored address: a PUT with an empty
list for a user who has one answers the same 400 **[I]**. `TestUnitSCIMUsersCreate`,
`TestUnitSCIMUsersReplace`, `TestAccSCIMUsersCreate` and `TestAccSCIMUsersWithoutEmail`
prove it.

**`active` and the four statuses (SR-07).** Owner decision 50 **[I]**; 7.x documents
`active` as a boolean and nothing about locked or invited users.

| Stored status | `active` reads | `active: true` | `active: false` |
|---|---|---|---|
| `enabled` | true | no change | becomes `disabled` |
| `invited` | true | no change | becomes `disabled` |
| `locked` | true | no change; the lock stays | becomes `disabled` |
| `disabled` | false | becomes `enabled` | no change |

`active: false` disables any user who is not protected (SR-12), whatever the status.
`active: true` re-enables a disabled user and never unlocks a locked one. A deactivation
that finds the user already disabled, and an activation that finds it not disabled,
succeed and change nothing. `TestUnitSetUserActive`, `TestAccSCIMUsersActiveReads` and
`TestAccSCIMUsersDeactivate` prove it; the token and session
consequences are [LIFE-02](https://github.com/weaveplatform/artifactweave/issues/2691)'s.

**Create (SR-08).** POST answers 201 with the user resource **(Vendor)**. The user is
stored in the `internal` realm (P22 ruling R10 **[I]**; it is what
`identity.Service.ProvisionUser` gives every new user), with no password and
`internal_password_disabled` on (owner decision 40), not an administrator, and enabled
unless the body says `active: false`. It joins the auto-join groups, as every new user
does (`internal/access/core/identity/identity.go` § `newUser`) **[I]**; `groups` in the
body adds none. A name that exists, in any letter case and in any realm, answers 409
with `scimType` `uniqueness` (owner decision 41; **RFC 7644 §3.3**; the reference page
documents the 409 **(Vendor)**). Nothing of the existing user changes. The created
user's first sign-in is gated by owner decision 47, whose rules
[LIFE-01a](https://github.com/weaveplatform/artifactweave/issues/2689) records in rows
SR-30 to SR-34. `TestAccSCIMUsersCreate` and `TestAccSCIMUsersCreateConflict` prove it.

**Replace (SR-09).** PUT answers 200 with the user resource, and 404 for a name that
does not exist: it never creates **(Vendor: the reference page documents 404 and no
201)**. A PUT changes the email (from `emails`, by SR-06's rule), the `externalId` and
the status (from `active`, by SR-07). An attribute the body leaves out keeps its stored value **[I]**;
RFC 7644 §3.5.1 lets a server keep or clear an omitted attribute, and an email cannot be
cleared. A PUT never changes the administrator flag, a role flag, `profile_updatable`,
`internal_password_disabled`, the realm, the groups or the password: none is a SCIM
attribute the server stores, and `groups` is read-only **(RFC 7643 §4.1.2)**. A PUT that
equals the stored state answers 200 and changes nothing. `TestAccSCIMUsersReplace` and
`TestUnitSCIMUsersWritesAreAtomic` prove it.

**Delete (SR-11).** DELETE answers 204 without a body, and 404 for a name that does not
exist **(Vendor)**. The stored effect is `identity.Service.DeleteUser`: the user, its
group and project memberships and its tokens go in one transaction. This is planned
(SCIM-04); sessions and approvals are
[LIFE-02](https://github.com/weaveplatform/artifactweave/issues/2691)'s.

**Protected principals (SR-12).** SCIM reads every user. It writes none of these (owner
decision 41 **[I]**): a user with the administrator flag, a user who is an effective
administrator through a group with administrator privileges, and the built-in `admin`
and `anonymous`. A PUT, a PATCH or a DELETE on one answers 403 without a `scimType` and
changes nothing; the body does not say which rule refused. A GET of each answers 200.
The refusal is decided inside the write's transaction, so a user who becomes an
administrator between admission and the write is still refused. This is planned
(SCIM-04).

## Groups

**Attributes (SR-14).** The typed schema is `ScimGroup`.

| Attribute | In a request | In a response | `model.Group` field |
|---|---|---|---|
| `schemas` | accepted, not checked | `urn:ietf:params:scim:schemas:core:2.0:Group` | none |
| `id` | accepted; compared with the path on PUT and PATCH (SR-05) | the group name | `Name` |
| `displayName` | required on create; compared with the path on PUT and PATCH | the group name | `Name` |
| `members[].value` | a user name, matched folded | the folded user name | `Members` |
| `members[].display` | ignored | the folded user name | none |
| `members[].$ref`, `members[].type` | ignored | not returned | none |
| `description` | stored | returned when not empty | `Description` |
| `externalId` | stored | returned when not empty | `ExternalID` |
| `meta` | ignored | `resourceType: Group` | none |

`id`, `displayName`, `description`, `members`, `schemas` and `meta` are the properties
of the 7.x list example **(Vendor)**; RFC 7643 §4.2 does not define `description`, and
it stays because 7.x documents it. The provider sends and decodes `id`, `displayName`
and `members` with `value` and `display` **(Client)**. A member is a user: `value` is a
user name, folded before it is matched, and a group cannot hold another group **[I]**.
A member that names no stored user refuses the whole request with 400 and `scimType`
`invalidValue`, and nothing is stored **[I]**; no source shows what 7.x answers. Another
schema URN Entra sends in `schemas` on a group create is accepted and ignored. This is
proved by `TestAccSCIMGroupsCreate`, `TestAccSCIMGroupsReadAndList` and
`TestAccSCIMGroupsRefusals`.

**Writes (SR-15).** POST answers 201 with the group resource, and 409 with `scimType`
`uniqueness` for a name that exists **(Vendor; RFC 7644 §3.3)**. The group is created
with `auto_join` and `admin_privileges` off and with the body's members.

SCIM is authoritative for a group it writes (owner decision 42 **[I]**). A PUT sets the
member list to exactly the body's `members`, removing every other member whatever added
them; a body without `members`, or with an empty list, empties the group. A PUT sets
`description` and `externalId` when the body carries them and leaves each unchanged when
it does not **[I]**. It never changes `auto_join`, `admin_privileges`, a role flag, the
realm or the realm attributes. A PUT answers 200 with the group resource, and 404 for a
name that does not exist.

A PATCH `add` adds the listed members, a `remove` removes them, and a `replace` of
`members` sets the list exactly. The reference page documents both 200 and 204 for a
group PATCH **(Vendor)** and does not say when each is sent. Every successful group
PATCH answers 204 without a body **[I]**: Microsoft states that a group PATCH "should
yield an HTTP 204 No Content" and that returning every member "isn't advisable", and
Okta accepts a 204 on a PATCH **(Client)**. A membership change deletes no token; a
removal takes effect at the user's next request (owner decision 45).

DELETE answers 204, and 404 for a name that does not exist **(Vendor)**. It does what
`identity.Service.DeleteGroup` does (P22 ruling R3): the group, its group and project
memberships and its grants in every permission go in one transaction. This is planned
(SCIM-05).

**Administrator groups (SR-12).** Every SCIM write to a group with administrator
privileges is refused with 403 and no `scimType`: a member change, a change of
`description` alone, any other PUT or PATCH, and a DELETE (owner decision 46, P22 ruling
R27 **[I]**). No SCIM body sets that privilege: `ScimGroup` has no attribute for it, and
a create always stores it off. So no SCIM write makes a user an effective administrator.
A write to an ordinary group may add or remove an administrator as a member (owner
decision 49 **[I]**): that is a write to the group, not to the administrator. This is
proved by `TestAccSCIMGroupsNeverGrantAdministrator`,
`TestUnitSCIMGroupsNeverGrantAdministrator` and `TestAccSCIMGroupsAdministratorMember`.

## Lists, filters and paging

**Filters (SR-13).** 7.x documents one filter for each list: `filter=userName eq
"username"` and `filter=displayName eq "groupName"` **(Vendor)**. Both verified
providers send exactly those lookups **(Client)**, and Microsoft states that Entra uses
only the operators `eq` and `and` **(Client)**. This server honours the grammar of RFC
7644 §3.4.2.2 over the attributes it stores **[I]**:

- Users: `id`, `userName`, `active`, `externalId`, `emails.value`, `emails.primary` and
  `groups.value`.
- Groups: `id`, `displayName`, `description`, `externalId`, `members.value` and
  `members.display`.
- Operators: `eq`, `ne`, `co`, `sw`, `ew`, `pr`, `gt`, `ge`, `lt` and `le`, joined by
  `and`, `or` and `not`, with parentheses and value paths (`emails[value eq "x"]`). A
  boolean admits `eq`, `ne` and `pr` only.
- Attribute names and operators are matched without regard to case **(RFC 7643 §2.1,
  RFC 7644 §3.4.2.2)**. A user name, an email and a member compare folded; an
  `externalId` and a group's `id` and `displayName` compare exactly, as group names do.
- An attribute SR-06 or SR-14 marks ignored, `meta` and `schemas` included, is accepted
  and matches no resource: the answer is 200 with an empty list. Entra can be configured
  to look a user up by `externalId`, and reads zero results as "create it" **(Client)**,
  so a user stored without one is found by `userName` only.
- Any other attribute, an operator the attribute's type does not admit, a value of the
  wrong type, a malformed filter and a filter over SR-20's bounds answer 400 with
  `scimType` `invalidFilter` **(RFC 7644 §3.4.2.2, §3.12)**.

The `userName eq` and `displayName eq` lookups are answered by one read of the named
user or group. Any other filter is answered by reading every user or group and matching
each (P22 ruling R18 **[I]**). `ParseFilter` checks a filter against the attribute
definitions, `Filter.Match` evaluates it and `Filter.Equality` reports the lookup
(`internal/access/core/scim`); `TestUnitSCIMFilterMatch`, `TestUnitSCIMFilterEquality`
and `TestUnitSCIMFilterRefusals` prove them, and `FuzzSCIMFilter` the bounds.

**Paging (SR-13).** `startIndex` is one-based; a value below 1, or none, is read as 1
**(RFC 7644 §3.4.2.4)**. `count` absent gives 100 resources and a `count` above 1000 is
answered with 1000, the values of `kernel.DefaultLimit` and `kernel.MaxLimit` (P22
ruling R4 **[I]**); 1000 is also `filter.maxResults` in SR-16. A `count` of 0 answers no
resources and the true `totalResults`, and a negative `count` is read as 0 **(RFC 7644
§3.4.2.4)**. A `startIndex` beyond the last match answers no resources. Results are in
ascending order of name (the folded user name, the group name), so a client that pages
sees every resource once **[I]**; Okta requires "the same ordering of results" across
pages **(Client)**. The answer carries `totalResults` (every match, not the page),
`startIndex` (the one used) and `itemsPerPage` (the number of resources in this answer),
all as JSON numbers, which Okta requires **(Client)**.

`excludedAttributes` is a comma-separated list, matched without regard to case. `groups`
leaves `groups` out of each user and `members` leaves `members` out of each group, on
the list and on the single read **[I]**; 7.x documents the parameter without its values
**(Vendor)**, and Entra sends `excludedAttributes=members` on every group read
**(Client)**. Any other name is ignored.

The declared paging class stands: `offset`, with `position: startIndex`, `size: count`
and `x-pagination-next: link`. RFC 7644 defines no `Link` header for a list, and a SCIM
client pages by `startIndex` and `totalResults`. [Decision 0043](decisions/0043-api-reliability.md)
§ "Paging classes and the next pointer" gives every `offset` list a `Link` header with `rel="next"` while more
results remain, and names SCIM's `startIndex` and `count` in that row, so the SCIM lists
send it as well **[I]**. `ResourceTypes` and `Schemas` stay `complete`. The user list is
proved by `TestAccSCIMUsersReadAndList` and `TestAccSCIMUsersFilterRefused`; the group
list by `TestAccSCIMGroupsReadAndList` and `TestAccSCIMGroupsRefusals`.

**Limits (SR-20).** All four are **[I]**; owner decision 36 holds the parsed grammar to
a stated contract, and the parser bounds nothing itself.

| Bound | Value | Reason | When exceeded |
|---|---|---|---|
| Filter or PATCH path length | 1024 bytes | The longest documented lookup is a name inside `userName eq "…"`; 1024 bytes leaves room for a compound filter and keeps the parser's recursion shallow | 400, `invalidFilter` for a filter, `invalidPath` for a path |
| Filter nesting | 16 levels of `not`, parentheses, value paths and logical operators | The documented clients send one comparison, or two joined by `and` | 400, `invalidFilter` |
| Operations in one PATCH | 1000 | Okta sends two in its membership example and Entra one member change per request; 1000 lets a client batch without letting one request hold a transaction open for long | 413, no `scimType` |
| Members in one request, and elements of any multi-valued attribute after a PATCH | 10000 | Each member is one membership row written in the request's transaction; 10000 names stay far below the 64 MiB management body limit | 413, no `scimType` |

RFC 7644 §3.7.4 answers 413 when a bulk request exceeds the server's operation or size
limit **(RFC)**; the two request-size bounds follow it by analogy. `tooMany` is not
used for them: RFC 7644 §3.12 defines it for a filter that yields too many results,
and no list answers it, because `count` is capped instead.

## PATCH

**User PATCH (SR-10).** 7.x titles the operation "DISABLE User" and describes it as one
that "can be used to disable" **(Vendor)**. The forms accepted are the ones the two
providers send **(Client)**:

- `replace` or `add` with `path: "active"` and a boolean value, or the string `"True"`
  or `"False"` in any letter case (Entra without its compliance flag).
- `replace` or `add` without a path, whose value is an object: `{"active": false}`
  (Okta), or an object whose keys are attribute names or paths (Entra with its flag).
- `replace` or `add` of the email: `emails[type eq "work"].value` with a string,
  `emails` with a list, or a pathless object holding either.
- `replace` of `userName` or `id` with the user's own name in any letter case, which
  changes nothing; another name is the rename refusal of SR-05.
- `add`, `replace` or `remove` of `externalId`, which stores or clears it. JFrog 7.184.0
  answers 400; see "Resource identity".
- Any operation on an attribute SR-06 marks ignored (`name.familyName`, `displayName`,
  an enterprise extension attribute), which succeeds and changes nothing.

These answer 400: a path that names an attribute SR-06 does not list (`invalidPath`); a
target that is read-only, which is `groups` (`mutability`); a `remove` of `userName`,
`active` or a stored address in `emails` (`mutability`, RFC 7644 §3.5.2.2); a `remove` without a path (`noTarget`); a value of the wrong type
(`invalidValue`); an `op` that is not `add`, `remove` or `replace` (`invalidSyntax`).
A PATCH is applied whole or not at all. It answers 200 with the user resource, the one
status the reference page documents **(Vendor)**. `ParsePatch` and `Patch.Apply` are the
engine, proved by `TestUnitSCIMPatchApply` and `TestUnitSCIMPatchRefusals`; the
operation by `TestAccSCIMUsersPatch`.

**Request forms (SR-17).** Each form below comes from the page named and is accepted
unless it says refused. The operation tables of SR-21 to SR-25 hold the whole requests.

| Form | Page | Answer |
|---|---|---|
| Operation names in capitals: `Add`, `Replace`, `Remove` | Microsoft tutorial ("Microsoft Entra ID emits the values of op as Add, Replace, and Remove") | accepted; `op` is matched without regard to case |
| Pathless `replace` or `add` with a value object: `{"active": false}`, `{"id": "…", "displayName": "…"}` | Okta reference | accepted; each key is an attribute name matched without regard to case |
| Pathless `replace` whose keys are paths: `{"name.givenName": "…", "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User:employeeNumber": "…"}` | Microsoft known issues (with the flag) | accepted; each key is parsed as a path |
| Value path with a sub-attribute: `emails[type eq "work"].value` | Microsoft tutorial | accepted; sets the sub-attribute of each matching element. When no element matches, `add` and `replace` both create the element with the filter's attribute set **[I]**: RFC 7644 §3.5.2.3 answers `noTarget` for the `replace`, and this server returns emails without a `type`, so Entra's default mapping would otherwise always fail |
| Value path that selects members: `members[value eq "x"]` on a `remove` | Okta reference; Microsoft known issues (with the flag) | accepted; every matching member goes, and no match is not an error (SR-19) |
| `remove` of `members` with the members in `value` instead of the path | Microsoft tutorial and known issues (without the flag) | accepted; each listed `value` is removed |
| `add` to `members` with a list of `{"value", "display"}` or `{"$ref": null, "value"}` | Okta reference; Microsoft tutorial | accepted; a member already present is not added twice |
| `replace` of `members` with a list | Okta reference | accepted; the list becomes the whole membership (owner decision 42) |
| Booleans as the strings `"True"` and `"False"` | Microsoft known issues (without the flag) | accepted in any letter case for a boolean attribute; any other string is 400 `invalidValue` |
| `excludedAttributes=members` | Microsoft tutorial | accepted (SR-13) |
| `filter=userName eq "x"`, `filter=displayName eq "x"` | JFrog reference pages; Okta reference; Microsoft tutorial | accepted (SR-13) |
| `replace` of `displayName`, `userName` or `id` with another value | Okta reference (group name update); Microsoft tutorial ("Update Group [Non-member attributes]", "Update User [Single-valued properties]") | refused: 400 `mutability` (SR-05). The same value is accepted |
| `remove` without a path and without a value | RFC 7644 §3.5.2.2 | refused: 400 `noTarget` |

`ParsePatch` reads each form and `Patch.Apply` applies it to a copy, so a refused
request changes nothing: `TestUnitSCIMPatchApply` has one case for each accepted row,
`TestUnitSCIMPatchRefusals` one for each refused row and each bound of SR-20,
`TestUnitSCIMPatchLeavesInputUntouched` proves the copy, and `FuzzSCIMPatch` fuzzes
all three. The path grammar of the pinned parser nests a value filter two levels at
most, so a path reaches SR-20's nesting bound only through brackets.

**Repeats (SR-19).** A repeated create answers 409 (SR-08, SR-15). A repeated PUT or
PATCH answers what the first did and changes nothing more. A repeated DELETE answers
404 **(RFC 7644 §3.6)**. No `ETag` is sent and no `If-Match` or `If-None-Match` is
honoured (P22 ruling R2); such a header is ignored. A PATCH `remove` whose value path
matches no member, or whose listed member is not in the group, changes nothing and is
not an error: it answers what any member PATCH answers (SR-15), never `noTarget`
**[I]**. RFC 7644 §3.5.2.2 defines no error for a `remove` filter that matches nothing,
and a provisioning client repeats a removal after a timeout: neither the Okta reference
nor the Microsoft tutorial shows a provider that needs an error there **(Client)**.
`noTarget` stays the answer for a `remove` with no path and no value, which names
nothing. The declared `x-idempotency` classes are right: the reads are `safe`, and each
write is `natural`, named by the user or group it addresses, so a retry of one meets the
state the first attempt left and cannot create a second resource.

## Discovery

**Documents (SR-16).** 7.x documents the four reads from 7.127.0 and publishes none of
their values **(Vendor)**, so the values are P22 ruling R2 **[I]**, written in the
shapes of RFC 7643 §5, §6 and §7 **(RFC)**.

`GET /ServiceProviderConfig` answers exactly:

```json
{
  "schemas": ["urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig"],
  "patch": {"supported": true},
  "bulk": {"supported": false, "maxOperations": 0, "maxPayloadSize": 0},
  "filter": {"supported": true, "maxResults": 1000},
  "changePassword": {"supported": false},
  "sort": {"supported": false},
  "etag": {"supported": false},
  "authenticationSchemes": [
    {
      "type": "oauthbearertoken",
      "name": "OAuth Bearer Token",
      "description": "Authentication scheme using the OAuth Bearer Token Standard",
      "specUri": "https://www.rfc-editor.org/info/rfc6750",
      "primary": true
    }
  ],
  "meta": {"resourceType": "ServiceProviderConfig"}
}
```

`GET /ResourceTypes` answers a list response (`totalResults` 2, `startIndex` 1,
`itemsPerPage` 2) of two resources, each with `schemas`
`["urn:ietf:params:scim:schemas:core:2.0:ResourceType"]` and `meta.resourceType`
`ResourceType`:

| `id` and `name` | `endpoint` | `description` | `schema` |
|---|---|---|---|
| `User` | `/Users` | `User Account` | `urn:ietf:params:scim:schemas:core:2.0:User` |
| `Group` | `/Groups` | `Group` | `urn:ietf:params:scim:schemas:core:2.0:Group` |

Neither lists a schema extension: the enterprise user extension is accepted and ignored
(SR-06), not supported.

`GET /Schemas` answers a list response of the two schema definitions,
`urn:ietf:params:scim:schemas:core:2.0:User` and
`urn:ietf:params:scim:schemas:core:2.0:Group`, and `GET /Schemas/{schemaId}` answers
one of them by that id, matched exactly. Any other id answers 404 **(Vendor: the
reference page documents the 404)**. Each definition has `id`, `name` (`User`, `Group`),
`description`, `meta.resourceType` `Schema`, and these attributes, which are the stored
ones of SR-06 and SR-14:

| Schema | Attribute | Type | Multi-valued | Required | Case exact | Mutability | Returned | Uniqueness |
|---|---|---|---|---|---|---|---|---|
| User | `userName` | string | no | yes | no | immutable | always | server |
| User | `active` | boolean | no | no | no | readWrite | default | none |
| User | `externalId` | string | no | no | yes | readWrite | default | none |
| User | `emails` | complex | yes | no | no | readWrite | default | none |
| User | `emails.value` | string | no | yes | no | readWrite | default | none |
| User | `emails.primary` | boolean | no | no | no | readWrite | default | none |
| User | `groups` | complex | yes | no | no | readOnly | default | none |
| User | `groups.value` | string | no | no | yes | readOnly | default | none |
| Group | `displayName` | string | no | yes | yes | immutable | always | server |
| Group | `description` | string | no | no | yes | readWrite | default | none |
| Group | `externalId` | string | no | no | yes | readWrite | default | none |
| Group | `members` | complex | yes | no | no | readWrite | default | none |
| Group | `members.value` | string | no | yes | no | immutable | default | none |
| Group | `members.display` | string | no | no | no | readOnly | default | none |

`id`, `meta` and `schemas` are the common attributes of RFC 7643 §3.1 and are not listed
in a schema definition, as in the RFC's own definitions (§8.7.1). `externalId` is listed
for both because this server stores it. `TestAccSCIMDiscovery`
compares the four documents with the golden copies under
`test/server/access/testdata/scim/`.

## Errors

**The error body (SR-04).** No 7.x page shows an error body: each reference page lists
status codes with a phrase and no schema **(Vendor)**. The Terraform provider decodes
every SCIM error into `SCIMErrorAPIModel`, whose fields are `status`, `detail` and
`schemas`, and reports `detail` **(Client, `resource_scim_user.go` § `SCIMErrorAPIModel`
and § `Create`)**. That is the body of RFC 7644 §3.12 and not the Access envelope, whose
members are `errors[].code` and `errors[].message`. Okta and Microsoft both show the RFC
body in their examples **(Client)**. No source shows the Access envelope on any status,
so P22 ruling R17 stands: **SCIM error body on every status (R17)**, under
`/access/api/v1/scim/v2/`, for 400, 401, 403, 404, 409, 413, 429, 501 and 503 alike.

The body is `{"schemas": ["urn:ietf:params:scim:api:messages:2.0:Error"], "status":
"<status>", "detail": "<text>"}`, with `scimType` added only when the error has one,
sent as `application/scim+json`. `status` is the HTTP status as a JSON string **(RFC
7644 §3.12)**, as Okta's and Microsoft's examples show it **(Client)**. The provider
declares that member as an integer; Go's decoder fills `detail` all the same and the
provider reads only `detail`, so the provider's messages do not depend on it. Whether
7.x sends a number is an open fact. The 401 keeps its `WWW-Authenticate` challenge and
the 429 and 503 their `Retry-After`.

| `scimType` | Status | Answered for |
|---|---|---|
| `invalidFilter` | 400 | a filter that is malformed, names an unknown attribute, misuses an operator, or exceeds SR-20's length or nesting |
| `invalidPath` | 400 | a PATCH path that is malformed, names an unknown attribute, or exceeds SR-20's length |
| `noTarget` | 400 | a `remove` with no path and no value |
| `invalidValue` | 400 | a missing `userName` or `displayName`, an `emails` element without an address, a value of the wrong type, a member that names no stored user |
| `invalidSyntax` | 400 | a body that is not the JSON the operation takes, or an `op` that is not `add`, `remove` or `replace` |
| `mutability` | 400 | a rename (SR-05), a write to a read-only attribute, a `remove` of a required attribute |
| `uniqueness` | 409 | a create for a name that exists |
| `tooMany` | 400 | defined by RFC 7644 §3.12 and listed for completeness; no operation answers it (SR-20) |

A 401, a 403 (the scope check of SR-02 and the protected principals of SR-12), a 404, a
413, a 429, a 501 and a 503 carry no `scimType`. `TestAccSCIMErrorBody` and
`TestUnitSCIMProfile` prove the body; the constants are
`TypeInvalidFilter` to `TypeUniqueness`, and `Refuse` builds the error.

## Provisioning clients

Owner decision 38: the clients are proven with scripted Okta and Entra sequences and
the real Terraform provider. The table below is written from the two providers'
published documentation, not from a live tenant.
[QUA-01](https://github.com/weaveplatform/artifactweave/issues/2695) replays it under
these step names. `Path` is relative to `/access/api/v1/scim/v2`. A resource is
addressed by the `id` its create returned, which is its name (SR-05). Values are
replaced by `{{user}}`, `{{group}}`, `{{email}}`, `{{member}}` and `{{member2}}`; a
value the server ignores keeps the sample the page shows, and the password Okta sends
is shown as the word `placeholder`. `—` marks an empty cell.

| Provider | Sequence | Step | Method | Path | Query | Headers | Body | Source | Read |
|---|---|---|---|---|---|---|---|---|---|
| Okta | user | lookup | GET | `/Users` | `filter=userName eq "{{user}}"&startIndex=1&count=100` | `Authorization` as configured (the JFrog recipe sets the token as an HTTP header), `User-Agent: Okta SCIM Client 1.0.0` | — | https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/ | 2026-12-23 |
| Okta | user | create | POST | `/Users` | — | as lookup | `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"{{user}}","name":{"givenName":"Test","familyName":"User"},"emails":[{"primary":true,"value":"{{email}}","type":"work"}],"displayName":"Test User","locale":"en-US","externalId":"00ujl29u0le5T6Aj10h7","groups":[],"password":"placeholder","active":true}` | https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/ | 2026-12-23 |
| Okta | user | read | GET | `/Users/{{user}}` | — | as lookup | — | https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/ | 2026-12-23 |
| Okta | user | update | PUT | `/Users/{{user}}` | — | as lookup | `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"id":"{{user}}","userName":"{{user}}","name":{"givenName":"Another","middleName":"Excited","familyName":"User"},"emails":[{"primary":true,"value":"{{email}}","type":"work","display":"{{email}}"}],"active":true,"groups":[],"meta":{"resourceType":"User"}}` | https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/ | 2026-12-23 |
| Okta | user | deactivate | PATCH | `/Users/{{user}}` | — | as lookup | `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","value":{"active":false}}]}` | https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/ | 2026-12-23 |
| Okta | user | reactivate | PATCH | `/Users/{{user}}` | — | as lookup | `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","value":{"active":true}}]}` (the page names activation as a PATCH and shows the body for deactivation only) | https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/ | 2026-12-23 |
| Okta | user | delete | not documented | — | — | — | — (the page states that Okta sends no DELETE for a user and sets `active` to false instead) | https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/ | 2026-12-23 |
| Okta | group | lookup | GET | `/Groups` | `filter=displayName eq "{{group}}"&startIndex=1&count=100` | as the user lookup | — | https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/ | 2026-12-23 |
| Okta | group | create | POST | `/Groups` | — | as the user lookup | `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":"{{group}}","members":[]}` | https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/ | 2026-12-23 |
| Okta | group | add-member | PATCH | `/Groups/{{group}}` | — | as the user lookup | `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"add","path":"members","value":[{"value":"{{member}}","display":"{{member}}"}]}]}` | https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/ | 2026-12-23 |
| Okta | group | remove-member | PATCH | `/Groups/{{group}}` | — | as the user lookup | `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"remove","path":"members[value eq \"{{member}}\"]"}]}` | https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/ | 2026-12-23 |
| Okta | group | replace-members | PATCH | `/Groups/{{group}}` | — | as the user lookup | `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"members","value":[{"value":"{{member}}","display":"{{member}}"},{"value":"{{member2}}","display":"{{member2}}"}]}]}` | https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/ | 2026-12-23 |
| Okta | group | rename | PATCH | `/Groups/{{group}}` | — | as the user lookup | `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","value":{"id":"{{group}}","displayName":"{{group}}-renamed"}}]}` | https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/ | 2026-12-23 |
| Okta | group | delete | DELETE | `/Groups/{{group}}` | — | as the user lookup | — | https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/ | 2026-12-23 |
| Entra | user | lookup | GET | `/Users` | `filter=userName eq "{{user}}"` | `Authorization: Bearer` with the secret token | — | https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups | 2026-12-23 |
| Entra | user | create | POST | `/Users` | — | `Authorization: Bearer`, `Content-Type: application/scim+json` | `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User","urn:ietf:params:scim:schemas:extension:enterprise:2.0:User"],"externalId":"0a21f0f2-8d2a-4f8e-bf98-7363c4aed4ef","userName":"{{user}}","active":true,"emails":[{"primary":true,"type":"work","value":"{{email}}"}],"meta":{"resourceType":"User"},"name":{"formatted":"givenName familyName","familyName":"familyName","givenName":"givenName"},"roles":[]}` | https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups | 2026-12-23 |
| Entra | user | read | GET | `/Users/{{user}}` | — | `Authorization: Bearer` | — | https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups | 2026-12-23 |
| Entra | user | update | PATCH | `/Users/{{user}}` | — | `Authorization: Bearer`, `Content-Type: application/scim+json` | `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"Replace","path":"emails[type eq \"work\"].value","value":"{{email}}"},{"op":"Replace","path":"name.familyName","value":"updatedFamilyName"}]}` | https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups | 2026-12-23 |
| Entra | user | deactivate | PATCH | `/Users/{{user}}` | — | `Authorization: Bearer`, `Content-Type: application/scim+json` | `{"Operations":[{"op":"Replace","path":"active","value":false}],"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"]}` (the known-issues page shows the value as the string `"False"` when the compliance flag is off) | https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups | 2026-12-23 |
| Entra | user | reactivate | PATCH | `/Users/{{user}}` | — | `Authorization: Bearer`, `Content-Type: application/scim+json` | `{"Operations":[{"op":"Replace","path":"active","value":true}],"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"]}` (the page requires "restoring the user active=true" and shows the body for disabling only) | https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups | 2026-12-23 |
| Entra | user | delete | DELETE | `/Users/{{user}}` | — | `Authorization: Bearer` | — | https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups | 2026-12-23 |
| Entra | group | lookup | GET | `/Groups` | `excludedAttributes=members&filter=displayName eq "{{group}}"` | `Authorization: Bearer` | — | https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups | 2026-12-23 |
| Entra | group | create | POST | `/Groups` | — | `Authorization: Bearer`, `Content-Type: application/scim+json` | `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group","http://schemas.microsoft.com/2006/11/ResourceManagement/ADSCIM/2.0/Group"],"externalId":"8aa1a0c0-c4c3-4bc0-b4a5-2ef676900159","displayName":"{{group}}","meta":{"resourceType":"Group"}}` | https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups | 2026-12-23 |
| Entra | group | add-member | PATCH | `/Groups/{{group}}` | — | `Authorization: Bearer`, `Content-Type: application/scim+json` | `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"Add","path":"members","value":[{"$ref":null,"value":"{{member}}"}]}]}` | https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups | 2026-12-23 |
| Entra | group | remove-member | PATCH | `/Groups/{{group}}` | — | `Authorization: Bearer`, `Content-Type: application/scim+json` | `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"Remove","path":"members","value":[{"$ref":null,"value":"{{member}}"}]}]}` | https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups | 2026-12-23 |
| Entra | group | replace-members | not documented | — | — | — | — (the page shows one `Add` or `Remove` per member change and no replacement of the list) | https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups | 2026-12-23 |
| Entra | group | rename | PATCH | `/Groups/{{group}}` | — | `Authorization: Bearer`, `Content-Type: application/scim+json` | `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"Replace","path":"displayName","value":"{{group}}-renamed"}]}` | https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups | 2026-12-23 |
| Entra | group | delete | DELETE | `/Groups/{{group}}` | — | `Authorization: Bearer` | — | https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups | 2026-12-23 |

**Okta's user sequence (SR-21).** Okta looks the user up by `userName`, creates it when
the list is empty, and reads it by `id` before an update. For an integration made with
the App Integration Wizard, which is what the JFrog recipe configures, every update is a
PUT of the whole user, deactivation and reactivation included; for an OIN integration
the attribute update is a PUT and the deactivation, the reactivation and a password
sync are PATCH requests **(Client)**. Both forms are accepted. Okta sends no DELETE for
a user.

**Okta's group push sequence (SR-22).** Okta looks a group up with `filter=displayName
eq` when it does not know the group's `id`, creates it with an empty member list, and
then sends member changes as a PATCH with `remove` and `add` operations (OIN) or as a
PUT of the whole group (App Integration Wizard). A full push is a PATCH `replace` of
`members`. A change of the group's name in Okta arrives as a pathless PATCH `replace`
whose value holds `id` and `displayName`, and Okta states that this operation
"triggers each time there's a group membership update operation" **(Client)**: so the
same request with the unchanged name must succeed, and it does (SR-05).

**Entra's user sequence (SR-23).** Entra looks the user up with `filter=userName eq`
(or the matching attribute its mapping names), creates it, and reads it by the returned
`id`. Updates are PATCH requests with one `Replace` per attribute, the email among them
as `emails[type eq "work"].value`. A soft delete is a PATCH that sets `active` to false,
as a boolean or, without the compliance flag, as the string `"False"`; restoring sets
it to true. A hard delete is a DELETE **(Client)**.

**Entra's group sequence (SR-24).** Entra looks a group up with
`excludedAttributes=members&filter=displayName eq`, reads it with
`excludedAttributes=members`, creates it without members, and then sends one PATCH per
member change: `Add` with the member in `value`, and `Remove` with the member in
`value` (without the flag) or in a value path (with it). It documents no replacement of
the whole list. A change of name is a PATCH `Replace` of `displayName` **(Client)**.

**Headers and refused steps (SR-25).** Okta sends its credential in `Authorization` as
the integration configures it and `User-Agent: Okta SCIM Client 1.0.0`; its examples
show no `Content-Type` or `Accept` on a request. Entra sends `Authorization: Bearer`
with the configured secret token, and `Content-Type: application/scim+json` on a
request with a body; the pages read show no `Accept` and no user agent **(Client)**.
The server needs none of the optional ones: it reads the bearer token, accepts either
JSON media type (SR-03) and does not negotiate on `Accept`. The two `rename` steps name
an operation SR-05 refuses: each answers 400 with `scimType` `mutability` and changes
nothing, and the same request carrying the current name succeeds. Okta's missing user
`delete` and Entra's missing `replace-members` have no request to answer.

**The Terraform provider (SR-18).** Both resources are in `pkg/platform` at v2.2.11
(commit 1dd3a352) **(Client)**.

| Resource | Call | Method and path | Body or decoded fields | Function |
|---|---|---|---|---|
| `platform_scim_user` | create | POST `access/api/v1/scim/v2/Users` | `schemas`, `userName`, `active`, `emails[value, primary]` | `resource_scim_user.go` § `Create` |
| `platform_scim_user` | read | GET `…/Users/{id}`, `id` the user name | decodes `userName`, `active`, `emails[value, primary]`, `groups[value]`, `meta` as a map of strings | § `Read`, § `fromAPIModel` |
| `platform_scim_user` | update | PUT `…/Users/{id}` | as create | § `Update` |
| `platform_scim_user` | delete | DELETE `…/Users/{id}` | none | § `Delete` |
| `platform_scim_user` | import | none; the import id is the user name, then a read | as read | § `ImportState` |
| `platform_scim_group` | create | POST `access/api/v1/scim/v2/Groups` | `schemas`, `id`, `displayName`, `members[value, display]` | `resource_scim_group.go` § `Create` |
| `platform_scim_group` | read | GET `…/Groups/{name}`, `name` the group `id` | decodes `id`, `displayName`, `members[value, display]`, `meta` as a map of strings | § `Read`, § `fromAPIModel` |
| `platform_scim_group` | update | PUT `…/Groups/{name}` | as create | § `Update` |
| `platform_scim_group` | delete | DELETE `…/Groups/{name}` | none | § `Delete` |
| `platform_scim_group` | import | none; the import id is the group `id`, then a read | as read | § `ImportState` |

The provider sends no PATCH and no list request. `username` and `emails` force a
replacement of the user when they change, and `id` and `display_name` of the group
likewise, so its PUT changes `active` and the group's `members` only. It writes what
the answer returns into its state, so a create or an update must answer the user name
and emails, and the members with `display`, as it sent them: user names in lower case
round-trip, and `display` must equal what the configuration holds, which is why a
response sets `display` to the member's name. Every error is decoded as
`SCIMErrorAPIModel` and reported by `detail` (SR-04).
[QUA-02](https://github.com/weaveplatform/artifactweave/issues/2696) runs the real
provider against these routes.

## First sign-in of a provisioned user

SCIM creates a user with no password in the `internal` realm (SR-08). 7.x signs a
stored user of the asserted name in through any enabled provider and has no setting
that designates one, so without a rule here whichever provider first asserted a
provisioned name would take the user over. P22 owner decision 47 and P22 ruling R10
close that with one setting and one stored mark **[I]**; the deviation is recorded in
[deviations](../implementation/deviations.md#security).

**The setting (SR-30).** `scim.sign_in_provider` names the one provider that may sign a
provisioned user in for the first time (P22 owner decision 47). It is a configuration
key only, with no REST route and no descriptor key (decision 52): 7.x defines neither,
and the Terraform provider could not set one. It is read at start, so a change needs a
restart (decision 53). Its values are:

| Value | Provider |
|---|---|
| empty (the default) | none |
| `ldap` | the directory sign-in, across every enabled LDAP setting |
| `saml:<name>` | the SAML provider `<name>` |
| `oauth:<name>` | the OAuth provider `<name>` |
| `crowd:default` | Crowd, of which there is one |
| `httpsso:default` | HTTP SSO, of which there is one |

Any other value refuses the start. The server does not check that the named provider
exists or is enabled: providers are created and removed through the API while the
server runs.

**The mark (SR-31).** A user created through SCIM is stored as pending its first
sign-in, in the column `users.sign_in_pending`. Only that column decides; the realm,
the missing password and the last login do not, because other writers set them. A
user created through the Access API, the legacy API, an import or a provider's
auto-creation is never pending, and every user stored before the column existed is
not pending. Exactly one thing clears the mark: a sign-in through the designated
provider, in the transaction that publishes it. Nothing sets it on an existing user.
No SCIM, Access or legacy write, replacing or patching, changes it, and a
deactivation followed by a reactivation leaves it as it was (decision 50). No API
response shows it.

**Refusals (SR-32).** A pending user asserted by any provider other than the
designated one is refused inside the publishing transaction, so a user SCIM creates
between the provider's answer and the publication is gated too. Nothing is stored: no
subject, no last login, no realm, and no failed login is counted, so a refusal can
never lock the user. A session another provider opened under the name before SCIM
created the user is refused at its next request. With the setting empty, or naming a
provider that does not exist or is not enabled, no pending user can sign in. The
client is answered exactly as for any other sign-in the server refuses to publish
(research 44, XR-10), and each refusal logs one warning,
`provisioned user refused before first sign-in`, with the attributes `user`,
`provider` (the provider that asked) and `designated` (the configured value, empty
when unset), and never the asserted subject or email. The local administrator is
unaffected: SCIM never creates or writes an administrator (decisions 41 and 46), and
an administrator's access token always works (research 44, XR-09).

**What follows from the gate.** Three cases the rule above decides, recorded here so
that none is read as an oversight (maintainer rulings of 2026-12-24 on
https://github.com/weaveplatform/artifactweave/issues/2689):

- A browser sign-in refused for a pending user answers what every publication refusal
  of a browser sign-in answers: `400` with the body `{"error":"approval_unavailable"}`,
  the same bytes an asserted administrator name gets. The `401` page is only for a
  failure at the provider. A password and a proxied header answer `401`.
- With LDAP and Crowd both enabled and Crowd designated, a password the directory
  accepts for a pending user is refused there and is not then offered to Crowd: the
  gate refuses the first provider that accepts the name, whichever it is, and does not
  go looking for the designated one.
- A password an administrator sets on a pending user signs that user in, and the user
  stays pending. Setting it is the administrator's act, as minting a token is
  (SR-33); it is not a provider's link, so it clears nothing.

**Recovery (SR-33).** To let another provider sign one provisioned user in, an
administrator deletes the user and creates it again through
`POST /access/api/v2/users` with `internal_password_disabled` on (decision 54). That
user is not pending, any enabled provider links it under research 43's rules, and SCIM
goes on managing it by its name. No action clears the mark on a user in place. A token
an administrator mints for a pending user works and leaves it pending: minting it is
the administrator's act, not a provider's link.

**Federation (SR-34).** The mark travels with the user in identity federation
(decision 55). A peer stores it for a user it creates from a change, and for a user it
already holds keeps the mark only while both its own copy and the incoming one carry
it, so a mark cleared on either side stays cleared and nothing a peer sends sets it
again. Each instance applies the gate with its own `scim.sign_in_provider`: a peer
with the setting unset refuses a pending user until the first sign-in elsewhere has
arrived.

## Linking provisioned users

Research 44 already decides how an external sign-in becomes a local user. This section
records what those rules mean for a user SCIM created, and the one rule P22 adds
(SR-38). Nothing here changes research 44's rules.

**Realm (SR-35).** A user SCIM creates is stored in the `internal` realm **[I]** (P22
ruling R10): no 7.x source shows the realm of a provisioned user, and a new realm value
would have to be taught to every rule that reads one. Every provider therefore treats
the user as one of another realm, which research 44 XR-04 links by name as long as the
user is not an administrator. The realm stays `internal` after any number of sign-ins.

**No password (SR-36).** The user has no password and `internal_password_disabled` on
(P22 owner decision 40) **[I]**. A `password` in a SCIM POST, PUT or PATCH is accepted
and ignored, as SR-06 and SR-10 record: it is never stored, returned or logged, and it
does not authenticate, by Basic or as an encrypted password. A SCIM replace or patch of
a user who already has a password, created through the Access API, leaves the hash,
`internal_password_disabled`, the realm and the administrator flag as they were.

**Sign-in (SR-37).** The user signs in only through an external provider (SAML, OAuth,
Crowd or HTTP SSO), linked by its folded user name alone (research 44, XR-04)
**[I]**, the first time through the designated provider (SR-30). A provider with
auto-creation off signs it in as well, because the user is stored (XR-02). Nothing is
matched by email or by `externalId`: SCIM's `externalId` is the provisioning client's
own key, not the SAML NameID or the OIDC `sub`, and is never an identifier or a
credential here. The first sign-in through a provider binds that provider's stable
subject, and a later one under the same name with another subject is refused (XR-03).
A deactivated user is refused by every provider and nothing is recorded (XR-07); a
password sign-in of one is refused before Crowd is asked. SAML's `email_attribute`
refreshes the stored email and OAuth's does not (XR-05); a later SCIM write sets it
again, and the last writer wins. A SCIM create for a name that exists, in any letter
case and any realm, answers 409 and changes nothing (SR-08), and no provider signs in
under the name of a stored `internal` administrator (XR-04), so neither path takes an
account over. A user SCIM deletes takes its subjects and tokens with it: the same name
created again is pending again (SR-31) and binds a new subject.

**Membership ownership (SR-38).** SCIM is authoritative for a group it writes (P22
owner decision 42), and a sign-in only adds groups unless the provider has a replace
control (XR-06). Crowd's `override_all_groups_upon_login` removes, at each sign-in, the
memberships Crowd itself added and no longer asserts. So that it cannot remove a member
SCIM lists, every member a SCIM PUT or PATCH names, in a body or in an `add` or
`replace` operation, stops being owned by any provider in that write's transaction
(P22 ruling R11) **[I]**, whether or not the write changes the member list. The rule
holds for an administrator listed in an ordinary group too (owner decision 49). A
member SCIM removes may be added again by a later sign-in only if the provider still
asserts the group, and that membership is then the provider's. A membership a provider
added to a group SCIM never listed it in is still the provider's to replace.

**LDAP-realm groups (SR-39).** Where HTTP SSO's `sync_ldap_groups` publishes the
directory's answer, the user leaves every `ldap`-realm group the directory does not
assert, whoever added the membership: the directory's answer becomes the user's
`ldap`-realm memberships (research 44, XR-06, the LDAP group rule), and SR-38 does not
change that **[I]**. No guard is added. A group SCIM creates is `internal`, so this
arises only when SCIM writes the members of a group imported from a directory.

## Deactivation, deletion and membership change

**The bound (SR-40).** On the instance that takes the write, no request that starts
after the write's transaction commits is served with the removed access (P22 ruling
R14) **[I]**. A request already authorised when the write committed completes (SR-44).
A federated peer is bounded from when it applies the change (SR-48).

What cuts each kind of access off, after this section's rules:

| Effective access | User deactivated (`active: false`) | User deleted | Membership removed |
|---|---|---|---|
| Access, reference and refresh tokens | Deleted in the write's transaction; enabling the user again restores none | Deleted in the write's transaction | Kept; the group's access stops at the next request |
| Encrypted password | Deleted with the tokens | Deleted with the tokens | Not affected |
| Registry tokens (stored nowhere, at most one hour) | Refused at their next use, because their user is; one issued to the holder of a stored token stays refused after a reactivation, because that token is deleted | Refused at their next use | Kept; refused the group's access at the next request |
| A token scoped `applied-permissions/groups:<group>` | Deleted with the tokens | Deleted with the tokens | Not affected: it acts through the group it names whether or not the user belongs to it |
| Basic with a password, or an external sign-in | Refused | Refused; the name is no user | Not affected |
| Browser SSO sessions | Ended when the write commits | Ended when the write commits | Kept |
| Approvals, pending or approved and not yet redeemed | Deleted when the write commits; an approved one redeems nothing | The same | Kept |
| Group-derived permissions | None are evaluated for a refused user | Memberships deleted with the user | Read from the store at each request's authorization |

**Tokens (SR-41).** The transition to disabled, from any other status, deletes every
token whose subject names the user, in any letter case, in the transaction that stores
the status (P22 ruling R5, P22 owner decision 50) **[I]**: access, reference and
refresh tokens, tokens an administrator minted for the user, the encrypted password,
and a transient token under the name. A write that leaves the status as it was deletes
nothing, so a repeated `active: false` does not delete a token an administrator minted
since. Enabling the user again restores nothing: nothing is kept aside, and the user
or an administrator issues new credentials. A SCIM delete deletes the same tokens, as a
delete through the Access and legacy APIs always did, and a user created again under
the name gets none back. A write whose token deletion fails rolls back whole: the user
stays enabled and every token stays.

**Sessions and approvals (SR-42).** When that transaction commits, and never for one
that rolls back, the instance ends the user's browser SSO sessions and deletes its
approvals, the approved ones awaiting redemption included (P22 ruling R15) **[I]**. A
logout leaves an approved approval redeemable (research 44, XR-12); a deactivation and
a deletion do not. No identity provider is asked to sign the user out, so the write
never waits on one. An administrator's delete of a user through the Access or legacy
API ends them as well. The security property does not rest on this step: every use of
a session or an approval rechecks the user in its own transaction and refuses a
disabled or deleted one, so a process that stops between the commit and the step
leaves nothing usable. Ending them removes what a later reactivation would otherwise
revive. Sessions live in one process (research 44, XR-11); on another replica they are
refused at their next use.

**Membership (SR-43).** A SCIM membership removal deletes no token and ends no session
(P22 owner decision 45) **[I]**. A principal's groups are read from the store at each
request's authorization, so the next request with a plain token, or with a registry
token, is refused what only the group granted, with the answer a missing permission
gives and never 401, and the same tokens work again once the user is a member again.
Deleting tokens on every group push would end every CI credential an identity
provider's sync touches. One kind of token is not affected by a removal: a token
scoped `applied-permissions/groups:<group>` acts through every group it names whether
or not its user belongs to it
([decision 0006](decisions/0006-authorization-native-permission-model.md), "Token
scopes"), so it is a grant of the group itself. It is cut off by revoking it or by
deactivating or deleting its user (maintainer ruling of 2026-12-24 on
https://github.com/weaveplatform/artifactweave/issues/2691).

**Requests in flight (SR-44).** Permissions are evaluated once per request (decision
0006), so a request that was authorised before the write committed, a long download
included, completes on the access it started with **[I]**. The next request with the
same credential is refused. This is the stated exception to SR-40, not a delay in it.

## Events and federation

**The user events (SR-45).** A user's deactivation, reactivation and deletion each
stage one durable module event in the transaction of the write (P22 owner decision 51)
**[I]**: `user.deactivated` when the stored status becomes `disabled` from any other,
`user.reactivated` when it leaves `disabled` for `enabled`, and `user.deleted` when the
user is deleted. The event is keyed by the user name. Its payload holds a version, the
outcome `committed`, the actor, the user name and, for an applied change, the source
instance (`applied_from`); it holds no email, group list, token identifier or secret.
A staging failure fails the write, and a write that rolls back stages nothing.

**Every path, one mechanism (SR-46).** The user stores report a status change and a
deletion from inside the write's transaction, and one middleware on every root
transaction stages the net change once the transaction's work has succeeded **[I]**.
Nothing above the stores stages, so every writer is covered: SCIM, the Access API, the
legacy API, the sign-in paths, and a change applied from a federated peer. One
transaction stages at most one event per user: a user disabled and enabled again
stages nothing, and one disabled and then deleted stages the deletion. A write that
leaves the status as it was stages nothing, and neither does creating a user, whatever
its status. A lock and an unlock stage none of the three: a lock has `user.locked`,
staged where the failed sign-in is counted, and an unlock has no event.

**Internal, and marked when applied (SR-47).** The three topics are for later
consumers. They are not webhook event types and the notifications module delivers none
of them (P22 ruling R12) **[I]**. The events are not federated: each instance stages
its own, for a write that started there and for one it applied. An applied write's
event carries the source instance in `applied_from`, which is empty otherwise (P22
ruling R26); a payload names no provider and no API. A consumer that forwards events
forwards only those with `applied_from` empty, or two instances would pass one change
back and forth. Applied writes stay quiet toward the identity feed, so applying a
change publishes nothing back to its source.

**The bound on a federated peer (SR-48).** A deactivation or a deletion reaches a peer
as the user's change in Access Federation, and on the peer no request that starts
after the peer has applied the change is served with the removed access (P22 ruling
R14) **[I]**. Until then the peer serves the user as before; how long that is depends
on the peers' reachability and is not bounded here. A change the peer holds as a
conflict, because it has its own user of that name, is not applied: the peer's user
stays as it is and stages no event.

**The peer's own tokens (SR-49).** A peer that applies a user's transition to disabled,
or a user's deletion, deletes every token whose subject names the user, in any letter
case, in the applying transaction: the tokens it issued itself, which no change from
the source names, as well as the source's (P22 owner decision 48) **[I]**. As on the
source (SR-41) it does so on the transition only, and a reactivation restores none. A
deletion through the Access or legacy API on the source is covered as a SCIM one is:
before this rule a peer kept its own tokens for a deleted user, and they acted for the
next user of the name.

**The group event (SR-50).** Every write that creates, changes or deletes a group, or
adds or removes a member, stages one durable module event, `group.changed`, in the
transaction of the write (P22 owner decision 51) **[I]**. It is keyed by the group name.
Its payload holds a version, the outcome `committed`, the actor, the group name, the
change (`created`, `updated`, `deleted`, or `members` for a change of members alone),
the folded user names added and removed, each list sorted, their counts and, for an
applied change, the source instance (`applied_from`). It holds no email, description,
realm attribute, token identifier or secret. Like the user events it is staged by the
one root-transaction middleware from what the stores report, is not a webhook event
type, is not federated, and fails the write when it cannot be staged (SR-45 to SR-47).
A membership change deletes no token and ends no session (SR-43): the event is for
later consumers and nothing depends on it.

**The writers (SR-51).** Five sources write a group or a membership, and the event
covers each because the stores report it, not the callers **[I]**:

| Source | Code | Store calls |
|---|---|---|
| The Access and legacy APIs, and SCIM | `internal/access/core/identity`: `CreateGroup`, `ReplaceGroup`, `UpdateGroupMembers`, `UpdateUserGroups`, `ImportGroup`, `PutGroup`, `PatchGroup`, `DeleteGroup`, and the user writes `PutUser`, `CreateUser`, `ProvisionUser`, `PatchUser`, `DeleteUser`, whose user row carries its groups | group create, update, delete, add and remove members; user create, update, delete |
| Sign-in group mapping (SAML, OAuth, Crowd, HTTP SSO) | `internal/access/core/federated/mapping.go`, `PublishGroups` | add and remove members |
| Sign-in user creation, which joins the auto-join groups | `internal/access/core/authn/external.go`, `newExternalUser`; `internal/access/core/authn/directory.go`, `directoryUser` | user create |
| LDAP group import and synchronisation | `internal/access/core/ldap/sync.go` | group create and update; add and remove members |
| A change applied from a federated peer | `internal/access/core/identitysync/applier.go`, `writeGroup`, `writeUser`, `remove` | group create, update, delete; user create, update, delete |

The one exclusion is the seed of a new installation (`internal/access/core/authn/seed.go`),
which creates the group `readers` and the built-in users and stages nothing (P22 ruling
R25): that is the installation's starting state, not a change to it. No other writer is
quiet, an applied one included. A user created through the identity service joins every
auto-join group, the seeded `readers` among them, and so stages one event for each.

**One net event per group (SR-52).** One root transaction stages at most one
`group.changed` per group, with the net change **[I]**. A member added and removed, or
removed and added, is in neither list. A group created and deleted stages nothing. A
group created is `created` whatever else the transaction wrote to it. A group deleted
is `deleted`, with the members it had before the transaction as removed. A group
deleted and created again is `updated`, with the difference of its members. An update
that stores the fields and the members it found stages nothing, so a replayed SCIM or
legacy PUT is silent; the stores compare the stored fields before they report an
update, and report only the member rows they inserted or deleted.

**The payload bound (SR-53).** The outbox refuses an event whose payload is over
64 KiB, and a refused event rolls back its write, so a large group would become
unwritable. The stager keeps the encoded payload under three quarters of that bound
**[I]**: when it would be larger, names are dropped from the end of the sorted removed
list and then from the end of the added list until it fits, and `truncated` is set.
`added_count` and `removed_count` are always the true counts, and a consumer that
needs every name reads the group. The outbox bound already applies to the payload
before its storage envelope, so the quarter left free is a margin chosen here, not a
need. A synchronisation that changes many groups stages one event per group, each
bounded so.

**A user's deletion (SR-54).** Deleting a user stages `user.deleted` and, in the same
transaction, one `group.changed` for each group the user was in, with the user as
removed (P22 ruling R24) **[I]**.

## Replay, concurrency and conflicts

A provisioning client repeats a write when its answer was lost, and sends several at
once. Each SCIM write is declared `natural` on the name it addresses (decision 0043,
"Idempotency classes"): a repeat converges on the state one request gives, though the
answer may differ. The answers are those of SR-08, SR-09, SR-10, SR-11, SR-15 and
SR-19; this section adds the stored state and the rules under concurrency.

| Write | First answer | Identical repeat | Stored after the first | Stored after a repeat |
|---|---|---|---|---|
| `POST Users` | 201 | 409 `uniqueness`, in any letter case of the name | one user, pending its first sign-in, in the auto-join groups | unchanged: the creation time, the groups and the pending mark are not written, and a mark the first sign-in has cleared stays cleared |
| `PUT Users/{username}` | 200 | 200 | the email and the status the body carries | unchanged |
| `PATCH Users/{username}` | 200 | 200 | the result of all its operations | unchanged; `active` true on an enabled or a locked user changes nothing (SR-07), and `active` false on a disabled one deletes nothing more (SR-41) |
| `DELETE Users/{username}` | 204 | 404 | no user, membership or token of the name | unchanged |
| `POST Groups` | 201 | 409 `uniqueness`, for the exact name only | one group with the listed members | unchanged |
| `PUT Groups/{groupName}` | 200 | 200 | exactly the listed members | unchanged |
| `PATCH Groups/{groupName}` | 204 | 204 | the result of all its operations | unchanged: a member added twice is a member once, and removing somebody who is no member removes nobody |
| `DELETE Groups/{groupName}` | 204 | 404 | no group, membership or grant of the name | unchanged |

**One name, one identity (SR-55).** A user name is one identity in any letter case: it
is folded to lower case before it is stored, so `Alice` and `alice` address one user
(research 05). A group name is exact: `Team` and `team` are two groups. Of several
concurrent creates of one user name, in any mix of letter case, or of one group name,
exactly one answers 201 and every other answers 409; none answers a server error and
one row is stored **[I]**. The name is the primary key of its table, so the store
refuses the second insert whatever the order, and that refusal is the 409: a create
does not look the name up first.

**Members are a set (SR-56).** A member add and a member remove are set operations
**[I]**. Adding a member who is one already changes nothing and is not an error.
Removing somebody who is no member changes nothing and answers as any member PATCH
does, 204, never `noTarget` (SR-19); `noTarget` answers only a `remove` with no path
and no value. A user is a member of a group once, however many requests added it.

**All or none (SR-57).** A PATCH applies all of its operations or none, as RFC 7644
§3.5.2 requires: they are applied to the resource in memory, and the result is stored
in one transaction.
A request whose second operation is refused stores nothing of its first.

**A serial order (SR-58).** Concurrent writes to one resource take effect in some
serial order **[I]**. Each write holds the administration guard from before its first
read of the resource to its last write, so no write computes from a state another has
since changed: concurrent adds of different members lose none. No conditional request
is offered (P22 ruling R2), so the last write in that order wins: a PUT replaces what
an earlier PATCH added and leaves what a later one adds (P22 owner decision 42).
Concurrent deactivations of one user all succeed, and no token of the user is left.

**No idempotency key (SR-59).** No provisioning client sends `Idempotency-Key` to a
SCIM operation and no 7.x source documents one, so none is declared. A SCIM request
that carries the header answers 400 before it is authenticated and writes nothing
(decision 0043, "A key where none is accepted") **[I]**.

## Decision register

| ID | Question | Answer | Class | Source | Consumer |
|---|---|---|---|---|---|
| SR-01 | Versions, providers and base path | SCIM from 7.17.0; the four discovery reads, `ServiceProviderConfig` among them, from 7.127.0; the twelve user and group pages name no version; verified providers Okta and Azure AD (Entra); base path `/access/api/v1/scim/v2` | Vendor | https://docs.jfrog.com/administration/docs/scim, https://docs.jfrog.com/administration/reference/getscimserviceproviderconfig.md | SCIM-02, QUA-01 |
| SR-02 | Authorization of the 16 operations | An administrator, or a token scoped `system:identities:r` for every GET (the four discovery reads included, which confirms P22 ruling R16 as documented), `:w` for POST, PUT and PATCH, `:d` for DELETE; research 05's scope row gains `d`; no enable switch exists (P22 ruling R1) | Vendor | https://docs.jfrog.com/administration/reference/getscimusers.md, https://docs.jfrog.com/administration/reference/deletescimuser.md, https://docs.jfrog.com/administration/reference/getscimschemas.md, https://docs.jfrog.com/administration/docs/scim | SCIM-02 |
| SR-03 | Media types | Requests: `application/scim+json` and `application/json` accepted. Success answers: `application/scim+json`, except `Schemas` and `Schemas/{schemaId}`, which answer `application/json` as their pages declare | Vendor | https://docs.jfrog.com/administration/reference/getscimschemas.md, https://docs.jfrog.com/administration/reference/getscimschemabyid.md, RFC 7644 §3.1, internal/platform/httpkit/middleware/middleware.go | SCIM-02 |
| SR-04 | The error body | SCIM error body on every status (R17): 400, 401, 403, 404, 409, 413, 429, 501 and 503 carry `schemas`, `status` as a string and `detail`, as `application/scim+json`; no 7.x source shows the Access envelope and the provider decodes the SCIM body. `scimType`: `invalidFilter`, `invalidPath`, `noTarget`, `invalidValue`, `invalidSyntax`, `mutability` and `tooMany` on 400, `uniqueness` on 409; none on any other status | Choice | P22 ruling R17 (https://github.com/weaveplatform/artifactweave/issues/2679); RFC 7644 §3.12; https://github.com/jfrog/terraform-provider-platform/blob/1dd3a35263a3c7e42fde86c0f14c55acc6b4b7f3/pkg/platform/resource_scim_user.go | SCIM-02, SCIM-03 |
| SR-05 | Resource identity, `externalId`, `meta` and renaming | `id` is the folded user name or the exact group name; a create returns the folded name and any casing addresses the same user. A user's `externalId` is stored in `model.User.ExternalID`, returned and filtered (captured on JFrog 7.184.0), which overturns P22 ruling R13, and a PATCH of it is stored where JFrog answers 400; a group's is stored in `model.Group.ExternalID` and returned. `meta` holds `resourceType` only. A PUT or PATCH naming another `userName`, `displayName` or `id` than the path answers 400 `mutability`; the same value is accepted | Choice | P22 ruling R13 (https://github.com/weaveplatform/artifactweave/issues/2679); https://docs.jfrog.com/administration/docs/scim; https://docs.jfrog.com/administration/reference/getscimusers.md; RFC 7644 §3.5.2 | SCIM-04, SCIM-05, LIFE-01b |
| SR-06 | User attributes | Stored and returned: `userName` and `id` (`Name`), `active` (`Status`), one `emails` element (`Email`; the `work` element, else the primary, else the first), `externalId` (`ExternalID`), `groups` (`Groups`, read-only), `meta.resourceType`. Ignored: `password` (never stored), every other RFC 7643 §4.1 attribute and the enterprise extension. A create without an email answers 201 and stores none (captured on JFrog 7.184.0); an `emails` element without an address answers 400 `invalidValue` | Choice | owner decision 40 (https://github.com/weaveplatform/artifactweave/issues/2679); https://docs.jfrog.com/administration/reference/getscimusers.md; internal/access/core/identity/identity.go | SCIM-04, QUA-02 |
| SR-07 | `active` and the four statuses | `active` reads false only for `disabled`; `invited`, `enabled` and `locked` read true. `true` re-enables a disabled user, never unlocks a locked one and changes no other status. `false` disables any user who is not protected, whatever the status | Choice | owner decision 50 (https://github.com/weaveplatform/artifactweave/issues/2679) | SCIM-04, LIFE-02 |
| SR-08 | User create | 201 with the user resource; realm `internal`; no password and `internal_password_disabled` on; not an administrator; joins the auto-join groups; 409 `uniqueness` for an existing name in any letter case and any realm; the first sign-in is gated by owner decision 47, recorded in rows SR-30 to SR-34 | Choice | owner decision 40, owner decision 41, owner decision 47, P22 ruling R10 (https://github.com/weaveplatform/artifactweave/issues/2679); https://docs.jfrog.com/administration/reference/createscimuser.md; RFC 7644 §3.3 | SCIM-04, LIFE-01a, LIFE-01b, LIFE-04 |
| SR-09 | User replace (PUT) | 200 with the user resource; 404 for an unknown name, never an upsert. Changes the email, the `externalId` and the status only, each only when the body carries it; never the administrator flag, a role flag, `profile_updatable`, `internal_password_disabled`, the realm, the groups or the password | RFC | RFC 7644 §3.5.1, RFC 7643 §4.1.2, https://docs.jfrog.com/administration/reference/updatescimuser.md | SCIM-04, QUA-02 |
| SR-10 | User PATCH | Accepted: `add` or `replace` of `active` with a path or pathless with a value object; of the email by `emails`, by `emails[type eq "work"].value` or pathless; of `externalId`, which a `remove` clears; of `userName` or `id` with the same name; of any ignored attribute (no change). Refused with 400: an unknown path (`invalidPath`), `groups` (`mutability`), a `remove` of `userName`, `active` or a stored address (`mutability`), a pathless `remove` (`noTarget`), a wrong-typed value (`invalidValue`). Answers 200 with the user resource | Client | https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/, https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups, https://docs.jfrog.com/administration/reference/patchscimuser.md, RFC 7644 §3.5.2 | SCIM-03, SCIM-04 |
| SR-11 | User delete | 204 without a body; 404 for an unknown name; the stored effect is `identity.Service.DeleteUser`: the user, its memberships and its tokens, in one transaction | Vendor | https://docs.jfrog.com/administration/reference/deletescimuser.md, internal/access/core/identity/identity.go | SCIM-04, LIFE-02 |
| SR-12 | Protected principals and administrator groups | A PUT, PATCH or DELETE on an administrator, on an effective administrator through a group, or on the built-in `admin` or `anonymous` answers 403 without a `scimType` and changes nothing; a GET of each answers 200. Every SCIM write to a group with administrator privileges (a member change, a `description` change alone, any other PUT or PATCH, a DELETE) answers 403 without a `scimType`, and no SCIM body sets that privilege. A write to an ordinary group may add or remove an administrator as a member | Choice | owner decision 41, owner decision 46, owner decision 49, P22 ruling R27 (https://github.com/weaveplatform/artifactweave/issues/2679) | SCIM-04, SCIM-05, LIFE-01b |
| SR-13 | Lists, filters and paging | Filters: the RFC 7644 grammar over the stored attributes (users: `id`, `userName`, `active`, `externalId`, `emails.value`, `emails.primary`, `groups.value`; groups: `id`, `displayName`, `description`, `externalId`, `members.value`, `members.display`); an ignored attribute matches nothing; anything else answers 400 `invalidFilter`. A filter other than the `userName eq` or `displayName eq` lookup reads every user or group. `startIndex` below 1 is 1; `count` absent is 100, 0 or negative answers no resources, above 1000 answers 1000; ascending order of name; `totalResults` counts every match, `itemsPerPage` the resources returned. `excludedAttributes` accepts `groups` and `members`. The class stays `offset` with `x-pagination-next: link` | Choice | P22 ruling R4, P22 ruling R18 (https://github.com/weaveplatform/artifactweave/issues/2679); RFC 7644 §3.4.2; internal/kernel/page.go; docs/research/decisions/0043-api-reliability.md | SCIM-03, SCIM-04, SCIM-05 |
| SR-14 | Group attributes | `id` and `displayName` (`Name`, exact), `members[value, display]` (`Members`; `value` a user name matched folded, `display` returned equal to it), `description` (`Description`), `externalId` (`ExternalID`), `meta.resourceType`. A member that names no stored user answers 400 `invalidValue` and nothing is stored | Vendor | https://docs.jfrog.com/administration/reference/getscimgroups.md, https://github.com/jfrog/terraform-provider-platform/blob/1dd3a35263a3c7e42fde86c0f14c55acc6b4b7f3/pkg/platform/resource_scim_group.go, internal/access/core/model/principal.go | SCIM-05, QUA-02 |
| SR-15 | Group writes | Create: 201 with the resource, 409 `uniqueness` for an existing name. PUT: 200 with the resource; the member list is set exactly; `description` and `externalId` change only when sent; `auto_join`, `admin_privileges`, role flags and the realm never change. PATCH: 204 without a body on every success, never 200. A membership change deletes no token. DELETE: 204; the effect of `identity.Service.DeleteGroup`, grants included | Choice | owner decision 42, owner decision 45, P22 ruling R3 (https://github.com/weaveplatform/artifactweave/issues/2679); https://docs.jfrog.com/administration/reference/patchscimgroup.md; https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups | SCIM-05, LIFE-04 |
| SR-16 | Discovery documents | `ServiceProviderConfig`: `patch.supported` true; `bulk.supported` false with `maxOperations` and `maxPayloadSize` 0; `filter.supported` true with `maxResults` 1000; `changePassword`, `sort` and `etag` false; one `authenticationSchemes` entry of type `oauthbearertoken`. `ResourceTypes`: `User` at `/Users` and `Group` at `/Groups`, no extension. `Schemas`: the core User and Group schema ids; `Schemas/{schemaId}` answers either and 404 for any other id | Choice | P22 ruling R2 (https://github.com/weaveplatform/artifactweave/issues/2679); RFC 7643 §5, §6, §7; https://docs.jfrog.com/administration/reference/getscimschemabyid.md | SCIM-02 |
| SR-17 | Request forms accepted or refused | Accepted: `op` in any letter case; pathless `add` and `replace` with a value object, and with keys that are paths; value paths (`members[value eq "x"]`, `emails[type eq "work"].value`, creating the element when none matches); a `remove` with its members in `value`; booleans as the strings `"True"` and `"False"`; `excludedAttributes=members`; the two lookup filters. Refused: a `replace` of `displayName`, `userName` or `id` with another value (400 `mutability`); a `remove` with no path and no value (400 `noTarget`) | Client | https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/, https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups, https://learn.microsoft.com/en-us/entra/identity/app-provisioning/application-provisioning-config-problem-scim-compatibility, RFC 7644 §3.5.2 | SCIM-03, SCIM-04, SCIM-05 |
| SR-18 | The Terraform provider's calls | `platform_scim_user`: POST `Users`, GET, PUT and DELETE `Users/{userName}`, import by user name; sends `schemas`, `userName`, `active`, `emails[value, primary]`; decodes those, `groups[value]` and `meta`. `platform_scim_group`: POST `Groups`, GET, PUT and DELETE `Groups/{id}`, import by `id`; sends and decodes `id`, `displayName`, `members[value, display]`, and decodes `meta`. No PATCH and no list. Errors are decoded as `status`, `detail` and `schemas` | Client | https://github.com/jfrog/terraform-provider-platform/blob/1dd3a35263a3c7e42fde86c0f14c55acc6b4b7f3/pkg/platform/resource_scim_user.go, https://github.com/jfrog/terraform-provider-platform/blob/1dd3a35263a3c7e42fde86c0f14c55acc6b4b7f3/pkg/platform/resource_scim_group.go | QUA-02 |
| SR-19 | Idempotency and concurrency | A repeated create answers 409; a repeated PUT or PATCH answers as the first did; a repeated DELETE answers 404; no `ETag` is sent and no `If-Match` is honoured. A PATCH `remove` that matches no member changes nothing and answers as any member PATCH does, never `noTarget`; `noTarget` is the answer only for a `remove` with no path and no value. The declared `x-idempotency` classes (`safe` reads, `natural` writes) are right | Choice | owner decision 41, owner decision 42 (https://github.com/weaveplatform/artifactweave/issues/2679); RFC 7644 §3.5.2.2, §3.6; https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/; https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups | SCIM-03, SCIM-04, SCIM-05, LIFE-04 |
| SR-20 | Limits | Filter or PATCH path: 1024 bytes (400 `invalidFilter` or `invalidPath`). Filter nesting: 16 levels (400 `invalidFilter`). Operations in one PATCH: 1000 (413, no `scimType`). Members in one request, and elements of a multi-valued attribute after a PATCH: 10000 (413, no `scimType`) | Choice | owner decision 36 (https://github.com/weaveplatform/artifactweave/issues/2679); RFC 7644 §3.7.4, §3.12 | SCIM-03, SCIM-05 |
| SR-21 | Okta's user sequence | lookup (GET with `filter=userName eq`), create (POST), read (GET by `id`), update (PUT of the whole user), deactivate and reactivate (PUT for an App Integration Wizard integration, PATCH pathless `replace` of `active` for an OIN one); Okta sends no DELETE for a user | Client | https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/ | SCIM-04, QUA-01 |
| SR-22 | Okta's group push sequence | lookup (GET with `filter=displayName eq`), create (POST with empty `members`), add-member and remove-member (PATCH `add` and `remove` with a value path, or a PUT), replace-members (PATCH `replace` of `members`), rename (pathless PATCH `replace` holding `id` and `displayName`, also sent with every membership update), delete (DELETE) | Client | https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/ | SCIM-05, QUA-01 |
| SR-23 | Entra's user sequence | lookup (GET with `filter=userName eq`), create (POST with the enterprise extension URN), read (GET by `id`), update (PATCH `Replace` per attribute, the email by `emails[type eq "work"].value`), deactivate and reactivate (PATCH `Replace` of `active`, the value a boolean or the string `"False"` or `"True"`), delete (DELETE) | Client | https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups, https://learn.microsoft.com/en-us/entra/identity/app-provisioning/application-provisioning-config-problem-scim-compatibility | SCIM-04, QUA-01 |
| SR-24 | Entra's group sequence | lookup (GET with `excludedAttributes=members&filter=displayName eq`), create (POST without members), add-member (PATCH `Add` of `members`), remove-member (PATCH `Remove` with the member in `value` or in a value path), one PATCH per member change; replace-members is not documented; rename (PATCH `Replace` of `displayName`), delete (DELETE) | Client | https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups, https://learn.microsoft.com/en-us/entra/identity/app-provisioning/application-provisioning-config-problem-scim-compatibility | SCIM-05, QUA-01 |
| SR-25 | Headers, and the answer to a refused step | Okta: `Authorization` as configured and `User-Agent: Okta SCIM Client 1.0.0`. Entra: `Authorization: Bearer` and `Content-Type: application/scim+json` on a request with a body. Neither documents `Accept`. A rename step answers 400 `mutability` and changes nothing; the same request with the current name succeeds | Client | https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/, https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups | SCIM-02, QUA-01 |
| SR-30 | Which provider may first sign a provisioned user in | The one `scim.sign_in_provider` names: empty (none), `ldap`, `saml:<name>`, `oauth:<name>`, `crowd:default` or `httpsso:default`; a configuration key only, read at start, so a change needs a restart; any other value refuses the start | Choice | P22 owner decisions 47, 52 and 53, P22 ruling R10 (https://github.com/weaveplatform/artifactweave/issues/2679) | LIFE-01a, LIFE-01b, QUA-03 |
| SR-31 | What makes a user pending, and what changes it | A SCIM create stores the mark `users.sign_in_pending`; no other create does. Only a sign-in through the designated provider clears it, in the publishing transaction. No SCIM, Access or legacy write sets or clears it, a deactivation and reactivation included, and no response shows it | Choice | P22 owner decisions 47 and 50 (https://github.com/weaveplatform/artifactweave/issues/2679) | LIFE-01a, LIFE-01b, SCIM-04 |
| SR-32 | A pending user asserted by another provider, or with the setting unset | Refused inside the publishing transaction with nothing stored and no failed login counted; answered as any sign-in the server refuses to publish; one warning `provisioned user refused before first sign-in` with `user`, `provider` and `designated`, never the subject or email. The local administrator and an administrator's token are unaffected | Choice | P22 owner decisions 41, 46 and 47 (https://github.com/weaveplatform/artifactweave/issues/2679); research 44 XR-09, XR-10 | LIFE-01a, QUA-03 |
| SR-33 | Moving one provisioned user to another provider | An administrator deletes the user and creates it through `POST /access/api/v2/users` with `internal_password_disabled` on; that user is not pending and SCIM goes on managing it. A token an administrator mints for a pending user works and leaves it pending | Choice | P22 owner decision 54 (https://github.com/weaveplatform/artifactweave/issues/2679) | LIFE-01a, QUA-03 |
| SR-34 | The mark across federated instances | It travels with the user; a peer stores it for a user it creates and never sets a cleared mark again; each instance applies its own `scim.sign_in_provider`, so a peer with it unset refuses a pending user until the first sign-in elsewhere has arrived | Choice | P22 owner decision 55 (https://github.com/weaveplatform/artifactweave/issues/2679) | LIFE-01a, LIFE-04 |
| SR-35 | The realm of a user SCIM creates | `internal`, and it stays `internal` after an external sign-in; no new realm value | Choice | [I] P22 ruling R10 (https://github.com/weaveplatform/artifactweave/issues/2679); no 7.x source shows a provisioned user's realm | LIFE-01b, QUA-03 |
| SR-36 | A provisioned user's password | None, with `internal_password_disabled` on. A `password` in a SCIM POST, PUT or PATCH is ignored: never stored, returned or logged, and it does not authenticate. A SCIM write to a user who has a password leaves the hash, `internal_password_disabled`, the realm and the administrator flag unchanged | Choice | [I] P22 owner decision 40 (https://github.com/weaveplatform/artifactweave/issues/2679) | LIFE-01b, SCIM-04, QUA-03 |
| SR-37 | How a provisioned user signs in | Only through an external provider, linked by folded user name under research 44 XR-02 to XR-05 and XR-07; nothing is matched by email or by `externalId`, which is never an identifier or a credential; the provider's subject is bound at its first sign-in; a deleted user's subjects and tokens go with it | Choice | [I] P22 owner decisions 40 and 41 (https://github.com/weaveplatform/artifactweave/issues/2679); research 44 XR-02, XR-03, XR-04, XR-05, XR-07 | LIFE-01b, QUA-03 |
| SR-38 | Who owns a membership SCIM lists | Every member a SCIM PUT or PATCH names stops being owned by any sign-in provider in that write's transaction, whether or not the list changes, so a provider's replace control cannot remove it; an administrator in an ordinary group included. A member SCIM removed returns only when a sign-in asserts the group, and is then the provider's | Choice | [I] P22 ruling R11, P22 owner decisions 42 and 49 (https://github.com/weaveplatform/artifactweave/issues/2679); research 44 XR-06 | LIFE-01b, SCIM-05 |
| SR-39 | HTTP SSO's `sync_ldap_groups` and an `ldap`-realm group SCIM writes | Where the setting publishes the directory's answer, the user leaves every `ldap`-realm group the directory does not assert, whoever added the membership; SR-38 does not change it and no guard is added | Choice | [I] research 44 XR-06 (the LDAP group rule); P22 baseline (https://github.com/weaveplatform/artifactweave/issues/2679) | LIFE-01b, QUA-03 |
| SR-40 | When removed access stops | On the instance that takes the write, no request that starts after the write's transaction commits is served with the removed access; a federated peer from when it applies the change (SR-48) | Choice | [I] P22 ruling R14 (https://github.com/weaveplatform/artifactweave/issues/2679) | LIFE-02, QUA-03 |
| SR-41 | A deactivated or deleted user's tokens | Every token whose subject names the user, the encrypted password included, is deleted in the write's transaction, only on the transition to disabled or on delete; a reactivation restores none; a failed deletion rolls the write back whole | Choice | [I] P22 ruling R5, P22 owner decisions 37 and 50 (https://github.com/weaveplatform/artifactweave/issues/2679) | LIFE-02, LIFE-03a, QUA-03 |
| SR-42 | A deactivated or deleted user's browser sessions and approvals | Ended once the write's outermost transaction commits and never for one that rolls back, approved approvals included, without asking a provider to sign out; every use rechecks the user, so the security property does not rest on the ending | Choice | [I] P22 ruling R15, P22 owner decision 37 (https://github.com/weaveplatform/artifactweave/issues/2679); research 44 XR-11 and XR-12 | LIFE-02, QUA-03 |
| SR-43 | A membership removal | Deletes no token and ends no session; the group's access stops at the user's next request with a plain or a registry token and returns with the membership; a token scoped `applied-permissions/groups:<group>` is not affected, and stops only when revoked or when its user is deactivated or deleted | Choice | [I] P22 owner decision 45 (https://github.com/weaveplatform/artifactweave/issues/2679); decision 0006, "Token scopes"; maintainer ruling of 2026-12-24 (https://github.com/weaveplatform/artifactweave/issues/2691) | LIFE-02, QUA-03 |
| SR-44 | A request in flight when the write commits | Completes on the access it started with; the next request with the same credential is refused | Choice | [I] decision 0006 (permissions are evaluated once per request); P22 ruling R14 (https://github.com/weaveplatform/artifactweave/issues/2679) | LIFE-02, QUA-03 |
| SR-45 | The user lifecycle events | `user.deactivated`, `user.reactivated` and `user.deleted` are staged in the write's transaction, keyed by the user name, with a payload of version, outcome, actor, user name and `applied_from`, and no email, group list, token identifier or secret; a staging failure fails the write | Choice | [I] P22 owner decision 51 (https://github.com/weaveplatform/artifactweave/issues/2679) | LIFE-03a, QUA-03 |
| SR-46 | Which writes stage them | Every write that changes a stored user's status into or out of `disabled`, or deletes a user, whatever made it (SCIM, the Access and legacy APIs, a sign-in, a change applied from a peer), because the stores report and one root-transaction middleware stages the net change; a create, an unchanged status, a lock and an unlock stage none | Choice | [I] P22 owner decision 51 (https://github.com/weaveplatform/artifactweave/issues/2679) | LIFE-03a, LIFE-03b |
| SR-47 | Who receives them | Internal: not webhook event types, and not federated; each instance stages its own, and an applied write's event names the source instance in `applied_from`, which a forwarding consumer must find empty | Choice | [I] P22 rulings R12 and R26 (https://github.com/weaveplatform/artifactweave/issues/2679) | LIFE-03a, LIFE-03b |
| SR-48 | When removed access stops on a federated peer | No request that starts after the peer has applied the change is served with the removed access; a change held as a conflict is not applied and stages nothing | Choice | [I] P22 ruling R14 (https://github.com/weaveplatform/artifactweave/issues/2679) | LIFE-03a, QUA-03 |
| SR-49 | A peer's own tokens for a user it is told is disabled or deleted | Deleted in the applying transaction with every other token whose subject names the user, on the transition to disabled or on delete, whichever API made the change on the source; a reactivation restores none | Choice | [I] P22 owner decision 48 (https://github.com/weaveplatform/artifactweave/issues/2679) | LIFE-03a, QUA-03 |
| SR-50 | The group event | `group.changed` is staged in the write's transaction, keyed by the group name, with a payload of version, outcome, actor, group name, change (`created`, `updated`, `deleted`, `members`), the sorted folded user names added and removed, their counts, `truncated` and `applied_from`, and no email, description, token identifier or secret; internal and not federated, as the user events are | Choice | [I] P22 owner decision 51, P22 ruling R12 (https://github.com/weaveplatform/artifactweave/issues/2679) | LIFE-03b |
| SR-51 | Which writes stage it | Every write that creates, changes or deletes a group or adds or removes a member, from each of the five sources (the Access and legacy APIs and SCIM; sign-in group mapping; sign-in user creation; LDAP import and synchronisation; a change applied from a peer), because the stores report it; the seed of a new installation alone stages nothing | Choice | [I] P22 owner decision 51, P22 ruling R25 (https://github.com/weaveplatform/artifactweave/issues/2679) | LIFE-03b |
| SR-52 | Netting within one transaction | At most one event per group: a member added and removed is in neither list; created and deleted stages nothing; created wins over updated; deleted wins over everything and lists the members the group had; deleted and created again is `updated`; a write that stores what is stored stages nothing | Choice | [I] P22 owner decision 51 (https://github.com/weaveplatform/artifactweave/issues/2679) | LIFE-03b, LIFE-04 |
| SR-53 | The payload bound | The encoded payload stays under three quarters of the outbox bound of 64 KiB: names are dropped from the end of the removed list, then of the added list, and `truncated` is set; the counts are always true; the quarter is a margin chosen here | Choice | [I] internal/platform/outbox, P22 owner decision 51 (https://github.com/weaveplatform/artifactweave/issues/2679) | LIFE-03b |
| SR-54 | A user's deletion | Stages `user.deleted` and, in the same transaction, one `group.changed` for each group the user was in | Choice | [I] P22 ruling R24 (https://github.com/weaveplatform/artifactweave/issues/2679) | LIFE-03b |
| SR-55 | One name, one identity, under concurrency | A user name is one identity in any letter case and a group name is exact; of several concurrent creates of one name exactly one answers 201 and every other 409, none a server error, and one row is stored | Choice | [I] P22 owner decision 41, P22 owner decision 47 (https://github.com/weaveplatform/artifactweave/issues/2679); docs/research/05-platform-identity-and-security-apis.md; internal/access/adapters/sql/migrations | LIFE-04 |
| SR-56 | Member add and remove | Set operations: adding a member twice changes nothing and is not an error; removing somebody who is no member changes nothing and answers 204 as SR-19 records, never `noTarget` | Choice | [I] P22 owner decision 42 (https://github.com/weaveplatform/artifactweave/issues/2679); RFC 7644 §3.5.2.1, §3.5.2.2 | LIFE-04 |
| SR-57 | A PATCH with several operations | Applies all of its operations or none | RFC | RFC 7644 §3.5.2; internal/access/core/scim | LIFE-04 |
| SR-58 | Concurrent writes to one resource | Take effect in some serial order under the administration guard; no add is lost; the last write wins, so a PUT replaces what an earlier PATCH added | Choice | [I] P22 owner decision 42, P22 ruling R2 (https://github.com/weaveplatform/artifactweave/issues/2679); internal/access/adapters/sql/project_authority.go | LIFE-04 |
| SR-59 | `Idempotency-Key` | Not declared for any SCIM operation; a request that carries one answers 400 before authentication and writes nothing | Choice | [I] docs/research/decisions/0043-api-reliability.md | LIFE-04 |

**Reserved rows.** SR-01 to SR-29 SCIM-01; SR-30 to SR-34 LIFE-01a; SR-35 to SR-39 LIFE-01b; SR-40 to SR-44 LIFE-02; SR-45 to SR-49 LIFE-03a; SR-50 to SR-54 LIFE-03b; SR-55 to SR-59 LIFE-04; SR-60 to SR-64 QUA-01; SR-65 to SR-69 QUA-02; SR-70 to SR-74 QUA-03. A ticket adds rows only in its own range, in number order, and a new `##` section of its own before `## Decision register` (LIFE-03b extends LIFE-03a's section instead). Rows are never renumbered.

SR-26 to SR-29 are unused. The ticket names are those of the
[P22 baseline](https://github.com/weaveplatform/artifactweave/issues/2679), whose
"Execution conventions" hold the same ranges.

## Acceptance matrix for the implementing tickets

These are cases, not runs: each consumer proves its own with named tests.

| Ticket | Negative and boundary cases it must prove | Rows |
|---|---|---|
| SCIM-02 | Each discovery read as an administrator and with `system:identities:r`; refused with 403 for a token of `:w` only, of `:d` only, a user without the scope and a project-bound token; 401 without credentials; 404 for an unknown schema id; the SCIM error body and media type on 401, 403, 404 and on the 501 of a stubbed operation; a token revoked after admission refused by the in-transaction recheck; a non-administrator cannot mint a `system:identities` token | SR-02, SR-03, SR-04, SR-16 |
| SCIM-03 | Each accepted filter and PATCH form of SR-13 and SR-17; each refusal with its status and `scimType`; the four bounds at the bound and one over; a refused operation anywhere in a PATCH leaves the resource unchanged; an ignored attribute in a filter matches nothing and in a PATCH changes nothing; a `remove` that matches nothing is not an error | SR-04, SR-10, SR-13, SR-17, SR-19, SR-20 |
| SCIM-04 | The lookup in another letter case; a create in another letter case of an existing name, and of a name in another realm (409); a create without an email (400); a password in a body never stored; `active` for each of the four statuses, read and written both ways; a locked user not unlocked; a PUT that leaves every non-SCIM field unchanged; a PUT for an unknown name (404, nothing created); a rename by PUT and by PATCH (400); every write to each protected principal (403, nothing changed) and a GET of each (200); `startIndex` 0, 1 and beyond the end; `count` absent, 0, 1 and above the maximum; `excludedAttributes=groups`; a repeated DELETE (404); a body over the management limit (413) | SR-05 to SR-13, SR-17, SR-19 |
| SCIM-05 | A create with an unknown member (400, nothing stored) and for an existing name (409); a PUT that removes members another path added; a PUT without `members` empties the group; each member PATCH form of SR-17; an `add` of an existing member and a `remove` of a non-member (204, nothing changed); one member over the bound (413); a rename by PUT and by PATCH (400) and the same name (accepted); every write to a group with administrator privileges (403, group unchanged); an administrator added to and removed from an ordinary group; `excludedAttributes=members`; a repeated DELETE (404); grants dropped by a DELETE | SR-05, SR-12 to SR-15, SR-17, SR-19, SR-20 |

## Open facts versus decisions

Nothing on this page was captured from a running Artifactory, Okta or Entra (owner
decision 38), except where it says "captured on JFrog 7.184.0". Each fact below would need a live capture before parity with 7.x can be
claimed on that point; until then the decision named stands. They are listed in
[research 12](12-open-questions.md#captures-still-needed-against-a-live-artifactory).

| Open fact | Decision in force | Rows |
|---|---|---|
| The error body 7.x sends on each status, and whether its `status` member is a JSON number (the provider declares an integer) or a string | The RFC 7644 §3.12 body with `status` as a string | SR-04 |
| The media type 7.x sends on `Schemas` and `Schemas/{schemaId}` | `application/json`, as the reference pages declare | SR-03 |
| The values of 7.x's `ServiceProviderConfig`, `ResourceTypes` and `Schemas` | The documents of SR-16 | SR-16 |
| Whether 7.x returns `meta` members beyond `resourceType`, and whether a group really carries `"meta": null` with a top-level `resourceType` | `meta.resourceType` only | SR-05 |
| What `active` reads on 7.x for a locked or an invited user | Owner decision 50 | SR-07 |
| When 7.x answers 200 and when 204 to a group PATCH | 204 always | SR-15 |
| 7.x's default and maximum `count` (its list examples show `itemsPerPage` 20) and its result order | 100 and 1000, ascending by name | SR-13 |
| The status and `scimType` 7.x answers to a rename, to a member that names no user, and to an unsupported filter | 400 `mutability`, 400 `invalidValue`, 400 `invalidFilter` | SR-05, SR-13, SR-14 |
| Which email 7.x stores when a request carries several, and what it answers to `emails[type eq "work"].value` | The `work` element, else the primary, else the first | SR-06, SR-17 |
| Whether a 7.x create joins the auto-join groups, and the realm it records | It joins them; realm `internal` | SR-08 |

No source read for this page contradicts an owner decision or a P22 ruling, and none
contradicts an implemented behaviour, so no linked issue is filed.
