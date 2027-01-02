# SCIM provisioning

This guide shows an operator how to connect Okta, Microsoft Entra ID or Terraform to artifactweave
so that they create, change and remove users and groups.

## What it is

SCIM is a standard way for an identity provider to manage users and groups in another system.
artifactweave serves SCIM 2.0 at one base URL:

```
<base>/access/api/v1/scim/v2
```

`<base>` is the public address of artifactweave, such as `https://artifacts.example.com`.
There is nothing to add between the host and `/access`.

- SCIM is always on. It has no enable switch. Who may call it is decided by the token's scope
  (see [The token](#the-token)).
- It has one setting, `scim.sign_in_provider`. See [Sign-in provider](#sign-in-provider).
- It needs no web console. Everything here is done with REST calls and the provider's own screens.
- It serves sixteen operations: users and groups (list, create, read, replace, patch, delete), and
  `ServiceProviderConfig`, `ResourceTypes`, `Schemas` and `Schemas/{schemaId}`.

The contract, with the source of each fact, is in [research 45](../research/45-scim-provisioning.md).

## The token

The provisioning client sends an access token. It needs three scopes:

| Scope | Allows |
|---|---|
| `system:identities:r` | every GET, discovery included |
| `system:identities:w` | POST, PUT and PATCH |
| `system:identities:d` | DELETE |

A token with only `:w` cannot read, and a token with only `:r` cannot write. Give the client all
three. An administrator's token works too, but a scoped token is the safer choice for a client.

Only an administrator can create a token with these scopes. A user without administrator rights
who asks for one gets 403.

Create the token with the Access API, as an administrator:

```sh
curl -X POST "<base>/access/api/v1/tokens" \
  -H "Authorization: Bearer <administrator token>" \
  -H "Content-Type: application/json" \
  -d '{"scope":"system:identities:r,w,d","expires_in":86400}'
```

`expires_in` is in seconds. Choose a lifetime that suits you, and make a new token before the
old one ends. The answer holds the token.

The server reads the token from `Authorization: Bearer <token>`. A request with no credentials
gets 401.

## Okta

Add a SCIM 2.0 application in Okta and set it as JFrog documents for Artifactory 7.x
([JFrog SCIM page](https://docs.jfrog.com/administration/docs/scim)):

- **SCIM connector base URL:** `<base>/access/api/v1/scim/v2`.
- **Unique identifier field for users:** `userName`.
- **Authentication mode:** HTTP Header. Paste the scoped token.
- **To App settings:** turn on Create Users, Update User Attributes and Deactivate Users.
- **Supported actions** JFrog lists: Import New Users and Profile Updates, Push New Users, Push
  Profile Updates and Push Group.

What the tests replay: a scripted Okta client replays the requests Okta documents
([Okta SCIM 2.0 reference](https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/)).
It looks a user up, creates it, reads it, updates it, deactivates and reactivates it, and creates
a group and pushes its members. It sends the token as `Authorization: Bearer <token>`. The pages
read do not say whether Okta adds the word `Bearer` to a pasted value, and this has not been
checked against Okta. Okta's import is not replayed.

Okta documents no user delete. It sets `active` to false instead. A user Okta deactivates is
disabled here, not deleted.

Okta's rename of a group arrives as a PATCH. A change of the group's name is refused with 400
(see [Limits](#limits)). The same request that keeps the current name is accepted.

## Microsoft Entra ID

Add a non-gallery application in Entra and open its Provisioning page. JFrog says the current
JFrog Artifactory template app should not be used with Azure AD
([JFrog SCIM page](https://docs.jfrog.com/administration/docs/scim)).

- **Tenant URL:** `<base>/access/api/v1/scim/v2`.
- **Secret token:** the scoped token.

Entra's **Test Connection** checks the address and the token by requesting a random user and group.
Microsoft's example of a lookup that finds nobody is answered 200 with an empty list
([Microsoft](https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups)).
artifactweave answers a lookup for a missing name with 200 and an empty list.

Attribute mappings. The Microsoft page does not list mappings that must stay. This is what the
server reads, so keep a mapping for each:

- Users: `userName` (the name), `active` and an email in `emails`. If several are sent, the one of type `work` is stored. A user
  sent without an email is created without one and receives no mail; an email that is blank is refused
  with 400. The server ignores every other user attribute.
- Groups: `displayName` (the name) and `members`. A member's `value` is a user name.

Match users on `userName` and groups on `displayName`. The server stores the `externalId` a client
sends for a user or a group, returns it and finds it with a filter, compared with regard to case. It
is the client's own key: a user is addressed by name, and no sign-in is linked by `externalId`. A user
created before the server stored it has none until the client sends it in a PUT or a PATCH.

Feature flag. Microsoft documents a flag, `aadOptscim062020`, that you put in the tenant URL. With it
Entra sends the standard forms for disabling a user and removing a group member. Without it Entra
sends the older forms. The server accepts both
([Microsoft known issues](https://learn.microsoft.com/en-us/entra/identity/app-provisioning/application-provisioning-config-problem-scim-compatibility)).

What the tests replay: a scripted Entra client replays the requests Microsoft documents. It looks a
user up, creates it, updates it, deactivates and reactivates it, deletes it, and creates a group and
adds and removes members. Entra documents no replacement of a group's whole member list, so none is
replayed.

## Terraform

The JFrog Terraform provider manages SCIM with the resources `platform_scim_user` and
`platform_scim_group`. A working example is in
[`deploy/artifactweave/terraform/scim`](../../deploy/artifactweave/terraform/scim/README.md). Give the
provider the base URL without `/artifactory`, and an administrator token or a token with
`system:identities:r,w,d`.

The provider replaces a user when its email changes. A user deleted outside Terraform makes the next
refresh fail, and the provider does not create it again.

## What provisioning creates

- **A user** has no password, and internal passwords are disabled for it. It signs in only through an
  external provider (SAML, OAuth, Crowd, HTTP SSO or LDAP), which matches it by name. A `password` in a
  SCIM body is ignored and never stored. The user is in the `internal` realm and is not an
  administrator. It joins the groups that are set to join every new user.
- **A group** has the members SCIM sets, exactly. When SCIM replaces a group's members, every other
  member goes, whoever added it. A member that SCIM lists is SCIM's from then on, so a later
  sign-in does not remove it.
- A name is one identity in any letter case for users. A create for a name that already exists, in
  any case and any realm, answers 409.

## Sign-in provider

A provisioned user has no password. If any provider could sign them in first, whichever provider
asserted the name first would take the account over. So one setting names the only provider that
may do it. The full rule is in
[First sign-in of a provisioned user](../research/45-scim-provisioning.md#first-sign-in-of-a-provisioned-user).

The setting is `scim.sign_in_provider`. It is listed in the
[configuration reference](configuration-reference.md#application-configuration-keys).

- Set it with the environment variable `ARTIFACTWEAVE_SCIM_SIGN_IN_PROVIDER` or the key in the
  configuration file. There is no command-line flag for it.
- A change needs a restart.
- It has no REST route and no descriptor key. The Terraform provider cannot set it.
- Its value is `ldap`, or `<kind>:<name>`. The kinds are `saml:<name>`, `oauth:<name>`,
  `crowd:default` and `httpsso:default`. Any other value stops the server starting. The server does
  not check that the provider exists.

Example. SAML sign-in is configured under the name `corp`. Start the server with:

```
ARTIFACTWEAVE_SCIM_SIGN_IN_PROVIDER=saml:corp
```

What the setting does:

1. A user created through SCIM who has never signed in can be signed in only by the provider the
   setting names. The first sign-in links the user to that provider.
2. Another provider that asserts the name is refused. Nothing is stored and no failed login is
   counted. The server logs `provisioned user refused before first sign-in`.
3. While the setting is empty, no user who has not yet signed in can sign in. Set it before the
   first users sign in. A user who is already linked is not affected. Users created by any other
   route are not affected either.

To release one user, delete it and create it again through the Access API as an administrator
(`POST /access/api/v2/users`, with `internal_password_disabled` on). That user is not marked, and any
enabled provider can sign it in. SCIM goes on managing it by name.

With federation, each instance applies its own setting. A peer where the setting is empty refuses a
marked user until the user's first sign-in somewhere else has reached it. A peer never marks again a
user that has been cleared.

7.x has no such setting. This is a recorded deviation:
[DV-221](../implementation/deviations.md).

## What active means

- `active` reads false only for a disabled user. A locked or invited user reads true.
- `active: true` turns a disabled user back on. It does not unlock a locked user.
- `active: false` disables any user who is not an administrator.
- An administrator re-enables a disabled user by sending the SCIM reactivation. No Access API field
  does it.

## Removal bound

What each change removes, and when.

| Change | What it removes | When |
|---|---|---|
| Deactivation (`active: false`) | The user's tokens, deleted in the same write. Browser sessions and pending approvals, ended as soon as the write commits | On the instance that took the write, every credential is refused from the next request. A request already authorised completes |
| Deletion of a user | The same as deactivation, and the user | The same as deactivation |
| Membership removal | The group's access only | At the user's next request. No token is deleted and no session is ended. The access returns if the user is added again |
| Deactivation or deletion on a federated peer | The peer deletes its own token records for the user. A session or approval there is refused at its next use | From the moment the peer applies the change, no request is served with the removed access. No delay is promised: it depends on the peers reaching each other |
| Reactivation | Nothing. Deleted tokens do not come back | The user issues new credentials |

One kind of token does not follow a membership removal: a token scoped
`applied-permissions/groups:<group>` keeps the access of the group it names, because it is a grant
of the group. It stops when it is revoked or when its user is deactivated or deleted.

Sessions and approvals live in one process. On another replica, a session or approval is refused at
its next use, because every use checks the user again.

## Limits

SCIM refuses or does not support these things.

- A write to an administrator, to an effective administrator through a group, or to the built-in
  `admin` and `anonymous` users answers 403. Reading them is allowed.
- Every write to a group that has administrator privileges answers 403: a member change, PUT, PATCH
  and DELETE. SCIM cannot give a group that privilege. An administrator may be added to, or
  removed from, an ordinary group.
- A user or a group cannot be renamed. The name is its id. A PUT or PATCH that names another
  `userName`, `displayName` or `id` answers 400 with `scimType` `mutability`.
- Bulk, sort, ETag and password change are not offered.
- A PATCH that sets `groups` on a user is refused. Set membership through the group.
- A list returns 100 resources when `count` is absent and at most 1000.
- A filter or PATCH path longer than 1024 bytes, or nested deeper than 16 levels, is refused with 400.
- A group member that names no user refuses the whole request with 400.
- A request carrying an `Idempotency-Key` header answers 400. A repeated request converges: a repeated
  create answers 409, a repeated DELETE answers 404, and a repeated PUT or PATCH changes nothing more.
- A password in a body is ignored.

## Evidence

The Okta and Entra sequences are replayed by scripted clients from each vendor's published
documentation, and the server has not been run against either hosted service; the Terraform provider
runs for real.
