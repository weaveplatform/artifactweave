// Package scim holds the rules of SCIM 2.0 provisioning (RFC 7643, RFC
// 7644): who may call it, what it tells a client about itself, the engine
// that reads the two small languages a provisioning client sends, the list
// filter and the PATCH path, and what each user operation does. Research 45
// (docs/research/45-scim-provisioning.md) is its contract.
//
// # Role
//
// access module, core layer. Its endpoints are access/adapters/http/scim,
// which reach it through the SCIM contract of access/api, bound in the
// module root. The filter and PATCH engine works on plain decoded JSON and
// knows no user or group: the callers give it the attribute definitions and
// map a resource to and from what they store. Users is such a caller. It
// stores nothing itself: every change of a user goes through
// access/core/identity, inside one transaction that Users opens.
//
// # Inputs
//
//   - The request's context: its principal, and the decider the router
//     resolved for it.
//   - The wanted action on the identities system area: read, write or delete
//     (research 45 SR-02).
//   - The module's Authenticator and Authorizer, for Recheck.
//   - A filter's text and a PATCH request's operations, with the Definitions
//     of the resource type: its schema URN, its attributes, and the names
//     and schema URNs a client may send that are accepted and ignored.
//   - A Resource: a SCIM resource as decoded JSON.
//   - For Users: the identity service and its store, a user name in any
//     letter case, a ListRequest (filter, startIndex, count and
//     excludedAttributes), and a body or a PATCH request's operations.
//
// # Outputs
//
//   - Authority: Check admits an administrator or a token whose scope covers
//     system:identities with the wanted action, and Recheck decides the same
//     again from the credential and the permissions as they are inside a
//     write's transaction. SCIM has no enable switch (P22 ruling R1).
//   - ServiceProviderConfig, ResourceTypes, Schemas and SchemaByID: the
//     discovery documents' content (research 45 SR-16), with DefaultCount
//     and MaxCount, the page sizes the list operations and the documents
//     share.
//   - ParseFilter and Filter: a filter checked against the definitions, with
//     Match for one resource and Equality for the single-attribute lookup
//     every client sends. Attribute names never regard case; string values
//     fold unless the definition is CaseExact (research 45 SR-13).
//   - ParsePatch and Patch: a PATCH request checked against the definitions,
//     in every form research 45 SR-10 and SR-17 record for Okta and
//     Microsoft Entra ID. Apply returns a changed copy and leaves its input
//     untouched; Touches tells which attributes a request changes.
//   - Users: Create, Get, List, Replace, Patch and Delete (research 45
//     SR-05 to SR-13). A created user is internal, enabled and has no
//     password. A replace or a patch changes the email and the status and
//     nothing else, the status through identity.Service.SetUserActive. No
//     write changes an administrator, an effective administrator, admin or
//     anonymous (SR-12); that is decided inside the write's transaction,
//     after the caller is admitted again.
//   - ListRequest, ListResult and DefinitionsOf: the list window (SR-13)
//     and the definitions of a resource type read from its schema, shared
//     by the user and the group rules.
//   - Refuse and the Type constants: a refusal with its HTTP status and
//     scimType (research 45 SR-04), an *apierror.Error the adapter passes
//     through. A detail repeats at most 64 bytes of the request and never a
//     stored value.
//   - MaxFilterLength, MaxFilterNesting, MaxPatchOperations and MaxMembers:
//     the bounds of research 45 SR-20. The pinned filter parser (go.mod)
//     only builds a tree; every bound, type check and evaluation is here.
//
// # References
//
//   - Research 45: docs/research/45-scim-provisioning.md, "Lists, filters
//     and paging", "PATCH" and "Decision register".
//   - RFC 7644 section 3.4.2.2 (filtering), section 3.5.2 (PATCH) and
//     section 3.12 (error types); RFC 7643 section 2.1 and 2.2 (attribute
//     names and caseExact).
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", and "Access and identity".
//   - Plan: docs/implementation/plan.md#p22-scim-and-identity-lifecycle.
//   - Context map: the access row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0019:
//     docs/research/decisions/0019-human-authentication-tiers.md.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Placeholders".
//
// # Status
//
// Authorization and discovery (SCIM-02), the filter and PATCH engine
// (SCIM-03) and the user rules (SCIM-04) are implemented. The group rules
// follow in P22.
package scim
