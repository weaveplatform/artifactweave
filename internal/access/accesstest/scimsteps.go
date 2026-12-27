package accesstest

import (
	"net/url"
	"slices"
)

// The SCIM request sequences of Okta and Microsoft Entra ID, as data: scripted
// replays of the request sequences Okta and Microsoft document; not Okta, not
// Microsoft Entra ID, and not evidence from either service (owner decision
// 38). Every request is written from research 45, § "Provisioning clients"
// (docs/research/45-scim-provisioning.md), which records each one with the
// page it was read from. Okta's pages were read on 2026-12-23 at
// https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/ and
// Microsoft's on 2026-12-23 at
// https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups.
//
// A provider that documents no request for a step has no such step, and a
// test that needs one says so instead of sending something else:
//
//   - Okta documents no user delete: it sets active to false and sends no
//     DELETE for a user, so OktaUserSteps has six steps.
//   - Entra documents no replacement of a group's member list: it sends one
//     Add or Remove per member change, so EntraGroupSteps has six steps.
//
// The two group rename steps name a change the server refuses (research 45
// SR-05); they are sent as the provider sends them, and the refusal is the
// test's to assert.

// SCIMBasePath is where the server serves SCIM; a step's Path is relative to
// it.
const SCIMBasePath = "/access/api/v1/scim/v2"

const (
	oktaSource  = "https://developer.okta.com/docs/api/openapi/okta-scim/guides/scim-20/"
	entraSource = "https://learn.microsoft.com/en-us/entra/identity/app-provisioning/use-scim-to-provision-users-and-groups"

	scimPatchOp = `"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"]`
)

// SCIMStep is one request of a provider's documented sequence. Path is
// relative to SCIMBasePath. Path, Query and Body may hold the placeholders
// {{user}}, {{group}}, {{email}}, {{member}} and {{member2}}, and nothing
// else is substituted. Source is the URL of the provider page that shows the
// request.
type SCIMStep struct {
	Name, Method, Path string
	Query              url.Values
	Body               string
	Source             string
}

// SCIM step names: the same names in every provider's sequence.
const (
	SCIMLookup         = "lookup"
	SCIMCreate         = "create"
	SCIMRead           = "read"
	SCIMUpdate         = "update"
	SCIMDeactivate     = "deactivate"
	SCIMReactivate     = "reactivate"
	SCIMDelete         = "delete"
	SCIMAddMember      = "add-member"
	SCIMRemoveMember   = "remove-member"
	SCIMReplaceMembers = "replace-members"
	SCIMRename         = "rename"
)

// OktaUserSteps is Okta's user sequence (research 45 SR-21): the lookup, the
// create, the read, the PUT that updates, and the PATCH that deactivates and
// reactivates. It has no delete step: Okta documents none.
func OktaUserSteps() []SCIMStep {
	user := func(name, method, path, body string) SCIMStep {
		return SCIMStep{Name: name, Method: method, Path: path, Body: body, Source: oktaSource}
	}
	lookup := user(SCIMLookup, "GET", "/Users", "")
	lookup.Query = url.Values{"filter": {`userName eq "{{user}}"`}, "startIndex": {"1"}, "count": {"100"}}
	return []SCIMStep{
		lookup,
		user(SCIMCreate, "POST", "/Users", `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],`+
			`"userName":"{{user}}","name":{"givenName":"Test","familyName":"User"},`+
			`"emails":[{"primary":true,"value":"{{email}}","type":"work"}],"displayName":"Test User",`+
			`"locale":"en-US","externalId":"00ujl29u0le5T6Aj10h7","groups":[],"password":"placeholder","active":true}`),
		user(SCIMRead, "GET", "/Users/{{user}}", ""),
		user(SCIMUpdate, "PUT", "/Users/{{user}}", `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],`+
			`"id":"{{user}}","userName":"{{user}}","name":{"givenName":"Another","middleName":"Excited","familyName":"User"},`+
			`"emails":[{"primary":true,"value":"{{email}}","type":"work","display":"{{email}}"}],`+
			`"active":true,"groups":[],"meta":{"resourceType":"User"}}`),
		user(SCIMDeactivate, "PATCH", "/Users/{{user}}",
			`{`+scimPatchOp+`,"Operations":[{"op":"replace","value":{"active":false}}]}`),
		user(SCIMReactivate, "PATCH", "/Users/{{user}}",
			`{`+scimPatchOp+`,"Operations":[{"op":"replace","value":{"active":true}}]}`),
	}
}

// OktaGroupSteps is Okta's group push sequence (research 45 SR-22). Its
// rename is the pathless replace Okta sends on a name change, which carries a
// new displayName.
func OktaGroupSteps() []SCIMStep {
	group := func(name, method, path, body string) SCIMStep {
		return SCIMStep{Name: name, Method: method, Path: path, Body: body, Source: oktaSource}
	}
	lookup := group(SCIMLookup, "GET", "/Groups", "")
	lookup.Query = url.Values{"filter": {`displayName eq "{{group}}"`}, "startIndex": {"1"}, "count": {"100"}}
	return []SCIMStep{
		lookup,
		group(SCIMCreate, "POST", "/Groups",
			`{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":"{{group}}","members":[]}`),
		group(SCIMAddMember, "PATCH", "/Groups/{{group}}", `{`+scimPatchOp+`,"Operations":[{"op":"add","path":"members",`+
			`"value":[{"value":"{{member}}","display":"{{member}}"}]}]}`),
		group(SCIMRemoveMember, "PATCH", "/Groups/{{group}}", `{`+scimPatchOp+`,"Operations":[{"op":"remove",`+
			`"path":"members[value eq \"{{member}}\"]"}]}`),
		group(SCIMReplaceMembers, "PATCH", "/Groups/{{group}}", `{`+scimPatchOp+`,"Operations":[{"op":"replace","path":"members",`+
			`"value":[{"value":"{{member}}","display":"{{member}}"},{"value":"{{member2}}","display":"{{member2}}"}]}]}`),
		group(SCIMRename, "PATCH", "/Groups/{{group}}", `{`+scimPatchOp+`,"Operations":[{"op":"replace",`+
			`"value":{"id":"{{group}}","displayName":"{{group}}-renamed"}}]}`),
		group(SCIMDelete, "DELETE", "/Groups/{{group}}", ""),
	}
}

// EntraUserSteps is Entra's user sequence (research 45 SR-23): PATCH requests
// with one Replace per attribute, a soft delete that sets active to false, and
// a DELETE. Its deactivation sends active as a boolean, the form of a tenant
// with the compliance flag on.
func EntraUserSteps() []SCIMStep {
	user := func(name, method, path, body string) SCIMStep {
		return SCIMStep{Name: name, Method: method, Path: path, Body: body, Source: entraSource}
	}
	lookup := user(SCIMLookup, "GET", "/Users", "")
	lookup.Query = url.Values{"filter": {`userName eq "{{user}}"`}}
	return []SCIMStep{
		lookup,
		user(SCIMCreate, "POST", "/Users", `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User",`+
			`"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User"],`+
			`"externalId":"0a21f0f2-8d2a-4f8e-bf98-7363c4aed4ef","userName":"{{user}}","active":true,`+
			`"emails":[{"primary":true,"type":"work","value":"{{email}}"}],"meta":{"resourceType":"User"},`+
			`"name":{"formatted":"givenName familyName","familyName":"familyName","givenName":"givenName"},"roles":[]}`),
		user(SCIMRead, "GET", "/Users/{{user}}", ""),
		user(SCIMUpdate, "PATCH", "/Users/{{user}}", `{`+scimPatchOp+`,"Operations":[`+
			`{"op":"Replace","path":"emails[type eq \"work\"].value","value":"{{email}}"},`+
			`{"op":"Replace","path":"name.familyName","value":"updatedFamilyName"}]}`),
		user(SCIMDeactivate, "PATCH", "/Users/{{user}}",
			`{"Operations":[{"op":"Replace","path":"active","value":false}],`+scimPatchOp+`}`),
		user(SCIMReactivate, "PATCH", "/Users/{{user}}",
			`{"Operations":[{"op":"Replace","path":"active","value":true}],`+scimPatchOp+`}`),
		user(SCIMDelete, "DELETE", "/Users/{{user}}", ""),
	}
}

// EntraGroupSteps is Entra's group sequence (research 45 SR-24). It has no
// replace-members step: Entra documents no replacement of the member list.
func EntraGroupSteps() []SCIMStep {
	group := func(name, method, path, body string) SCIMStep {
		return SCIMStep{Name: name, Method: method, Path: path, Body: body, Source: entraSource}
	}
	lookup := group(SCIMLookup, "GET", "/Groups", "")
	lookup.Query = url.Values{"excludedAttributes": {"members"}, "filter": {`displayName eq "{{group}}"`}}
	return []SCIMStep{
		lookup,
		group(SCIMCreate, "POST", "/Groups", `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group",`+
			`"http://schemas.microsoft.com/2006/11/ResourceManagement/ADSCIM/2.0/Group"],`+
			`"externalId":"8aa1a0c0-c4c3-4bc0-b4a5-2ef676900159","displayName":"{{group}}","meta":{"resourceType":"Group"}}`),
		group(SCIMAddMember, "PATCH", "/Groups/{{group}}", `{`+scimPatchOp+`,"Operations":[{"op":"Add","path":"members",`+
			`"value":[{"$ref":null,"value":"{{member}}"}]}]}`),
		group(SCIMRemoveMember, "PATCH", "/Groups/{{group}}", `{`+scimPatchOp+`,"Operations":[{"op":"Remove","path":"members",`+
			`"value":[{"$ref":null,"value":"{{member}}"}]}]}`),
		group(SCIMRename, "PATCH", "/Groups/{{group}}", `{`+scimPatchOp+`,"Operations":[{"op":"Replace",`+
			`"path":"displayName","value":"{{group}}-renamed"}]}`),
		group(SCIMDelete, "DELETE", "/Groups/{{group}}", ""),
	}
}

// SCIMStepNames returns the names of steps, in order.
func SCIMStepNames(steps []SCIMStep) []string {
	names := make([]string, len(steps))
	for i, s := range steps {
		names[i] = s.Name
	}
	return names
}

// SCIMStepNamed returns the step called name, and whether the sequence has
// one. A test that needs a step the provider does not document finds none
// here, and says so.
func SCIMStepNamed(steps []SCIMStep, name string) (SCIMStep, bool) {
	i := slices.IndexFunc(steps, func(s SCIMStep) bool { return s.Name == name })
	if i < 0 {
		return SCIMStep{}, false
	}
	return steps[i], true
}
