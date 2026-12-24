package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/middleware"
)

// seedSCIMTokens issues one token for each action of the identities area,
// for the plain user: tok-identities-r, -w and -d. A status row names one
// in its as field, so each SCIM route shows that its own action admits and
// the other two do not (research 45 SR-02).
func seedSCIMTokens(t *testing.T, tokens *token.Service, secrets statusSecrets) {
	t.Helper()
	for _, action := range []string{"r", "w", "d"} {
		scope, err := kernel.ParseScope("system:identities:" + action)
		if err != nil {
			t.Fatal(err)
		}
		hour := time.Hour
		issued, err := tokens.Issue(t.Context(), token.Request{Username: "user", Scope: scope, ExpiresIn: &hour, ByAdmin: true})
		if err != nil {
			t.Fatal(err)
		}
		secrets["tok-identities-"+action+"-access"] = issued.AccessToken
	}
}

// scimSeededUsers are the users the SCIM user rows read, change and delete.
// Each row that changes one has its own, so no row depends on another.
var scimSeededUsers = []string{
	"scim-read", "scim-put-admin", "scim-put-token", "scim-patch-admin", "scim-patch-token", "scim-del-admin", "scim-del-token",
}

// scimSeededGroups are the groups the SCIM group rows read, change and
// delete, each row that changes one with its own; scimAdminGroup is the one
// with administrator privileges.
var scimSeededGroups = []string{
	"scim-g-read", "scim-g-put-admin", "scim-g-put-token", "scim-g-patch-admin", "scim-g-patch-token", "scim-g-del-admin",
	"scim-g-del-token", scimAdminGroup,
}

const scimAdminGroup = "scim-g-admins"

// seedSCIMFixture seeds what the SCIM rows read and write. The discovery
// rows need nothing stored.
func seedSCIMFixture(t *testing.T, db RouterStore) {
	t.Helper()
	for _, name := range scimSeededUsers {
		u := accesstest.User{
			Name: name, Email: name + "@example.com", Realm: "internal", Status: "enabled",
			InternalPasswordDisabled: true,
		}
		if err := db.Users().Create(t.Context(), u); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range scimSeededGroups {
		g := accesstest.Group{Name: name, Realm: "internal", Members: []string{"scim-read"}}
		// Every write to a group with administrator privileges is refused
		// (research 45 SR-12); its member is seeded for nothing else.
		g.AdminPrivileges = name == scimAdminGroup
		if err := db.Groups().Create(t.Context(), g); err != nil {
			t.Fatal(err)
		}
	}
}

// scimStatusRows covers the SCIM discovery reads: an administrator and a
// token scoped system:identities:r are admitted; a token of another action,
// a user without the scope and no credentials are refused. Every refusal is
// checked against the SCIM error body, the profile of these paths.
func scimStatusRows() []statusCase {
	const base = "/access/api/v1/scim/v2"
	var rows []statusCase
	for _, r := range []struct{ route, path string }{
		{"GET " + base + "/ServiceProviderConfig", base + "/ServiceProviderConfig"},
		{"GET " + base + "/ResourceTypes", base + "/ResourceTypes"},
		{"GET " + base + "/Schemas", base + "/Schemas"},
		{"GET " + base + "/Schemas/{schemaId}", base + "/Schemas/urn:ietf:params:scim:schemas:core:2.0:Group"},
	} {
		rows = append(rows,
			statusCase{r.route, r.path, "admin", "", 200},
			statusCase{r.route, r.path, "tok-identities-r", "", 200},
			statusCase{r.route, r.path, "tok-identities-w", "", 403},
			statusCase{r.route, r.path, "tok-identities-d", "", 403},
			statusCase{r.route, r.path, "user", "", 403},
			statusCase{r.route, r.path, "", "", 401},
		)
	}
	rows = append(rows, statusCase{
		"GET " + base + "/Schemas/{schemaId}", base + "/Schemas/urn:example:none", "admin", "", 404,
	})
	rows = append(rows, scimUserStatusRows()...)
	return append(rows, scimGroupStatusRows()...)
}

// scimUserStatusRows covers the six user operations (SCIM-04). Each admits
// an administrator and the token of its own action, and refuses the tokens
// of the other two, a user without the scope and a request without
// credentials; a token of the wrong action is refused on an unknown name
// too, before it learns whether the user exists (research 45 SR-02). The
// rest are the refusals of SR-05, SR-08, SR-10, SR-12 and SR-13, and the
// management body cap.
func scimUserStatusRows() []statusCase {
	const (
		list  = "GET /access/api/v1/scim/v2/Users"
		post  = "POST /access/api/v1/scim/v2/Users"
		get   = "GET /access/api/v1/scim/v2/Users/{username}"
		put   = "PUT /access/api/v1/scim/v2/Users/{username}"
		patch = "PATCH /access/api/v1/scim/v2/Users/{username}"
		del   = "DELETE /access/api/v1/scim/v2/Users/{username}"
		users = "/access/api/v1/scim/v2/Users"
	)
	user := func(name string) string {
		return `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"` + name +
			`","password":"Placeholder-1","emails":[{"value":"` + name + `@example.com","primary":true}]}`
	}
	operations := func(op string) string {
		return `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[` + op + `]}`
	}
	deactivate := operations(`{"op":"replace","path":"active","value":false}`)
	// One byte over the cap, which the router refuses before it reads on.
	oversized := `{"userName":"scim-oversized","x":"` + strings.Repeat("x", middleware.ManagementBodyLimit) + `"}`
	return []statusCase{
		{list, users, "admin", "", 200},
		{list, users + "?filter=userName%20eq%20%22scim-read%22&count=1", "tok-identities-r", "", 200},
		{list, users, "tok-identities-w", "", 403},
		{list, users, "tok-identities-d", "", 403},
		{list, users, "user", "", 403},
		{list, users, "", "", 401},
		{list, users + "?filter=userName%20eq", "admin", "", 400},
		{list, users + "?filter=shoeSize%20eq%209", "tok-identities-r", "", 400},

		{post, users, "admin", user("scim-made-by-admin"), 201},
		{post, users, "tok-identities-w", user("scim-made-by-token"), 201},
		{post, users, "tok-identities-r", user("scim-refused-r"), 403},
		{post, users, "tok-identities-d", user("scim-refused-d"), 403},
		{post, users, "user", user("scim-refused-user"), 403},
		{post, users, "", user("scim-refused-nobody"), 401},
		{post, users, "tok-identities-w", user("SCIM-Read"), 409},
		{post, users, "admin", `{"emails":[{"value":"nameless@example.com"}]}`, 400},
		{post, users, "admin", `{"userName":"scim-no-email"}`, 400},
		{post, users, "admin", oversized, 413},

		{get, users + "/scim-read", "admin", "", 200},
		{get, users + "/SCIM-READ", "tok-identities-r", "", 200},
		{get, users + "/admin", "tok-identities-r", "", 200},
		{get, users + "/scim-read", "tok-identities-w", "", 403},
		{get, users + "/scim-read", "tok-identities-d", "", 403},
		{get, users + "/scim-read", "user", "", 403},
		{get, users + "/scim-read", "", "", 401},
		{get, users + "/scim-none", "admin", "", 404},
		{get, users + "/scim-none", "tok-identities-w", "", 403},

		{put, users + "/scim-put-admin", "admin", user("scim-put-admin"), 200},
		{put, users + "/scim-put-token", "tok-identities-w", `{"userName":"scim-put-token","active":false}`, 200},
		{put, users + "/scim-read", "tok-identities-r", user("scim-read"), 403},
		{put, users + "/scim-read", "tok-identities-d", user("scim-read"), 403},
		{put, users + "/scim-read", "user", user("scim-read"), 403},
		{put, users + "/scim-read", "", user("scim-read"), 401},
		{put, users + "/scim-none", "admin", user("scim-none"), 404},
		{put, users + "/scim-none", "tok-identities-r", user("scim-none"), 403},
		{put, users + "/scim-read", "tok-identities-w", user("scim-renamed"), 400},
		{put, users + "/admin", "tok-identities-w", `{"userName":"admin","active":false}`, 403},

		{patch, users + "/scim-patch-admin", "admin", deactivate, 200},
		{patch, users + "/scim-patch-token", "tok-identities-w", operations(`{"op":"Replace","value":{"active":"False"}}`), 200},
		{patch, users + "/scim-read", "tok-identities-r", deactivate, 403},
		{patch, users + "/scim-read", "tok-identities-d", deactivate, 403},
		{patch, users + "/scim-read", "user", deactivate, 403},
		{patch, users + "/scim-read", "", deactivate, 401},
		{patch, users + "/scim-none", "admin", deactivate, 404},
		{patch, users + "/scim-none", "tok-identities-d", deactivate, 403},
		{patch, users + "/scim-read", "tok-identities-w", operations(`{"op":"replace","path":"shoeSize","value":9}`), 400},
		{patch, users + "/scim-read", "tok-identities-w", operations(`{"op":"add","path":"groups","value":[{"value":"readers"}]}`), 400},
		{patch, users + "/admin", "admin", deactivate, 403},

		{del, users + "/scim-del-admin", "admin", "", 204},
		{del, users + "/scim-del-token", "tok-identities-d", "", 204},
		{del, users + "/scim-read", "tok-identities-r", "", 403},
		{del, users + "/scim-read", "tok-identities-w", "", 403},
		{del, users + "/scim-read", "user", "", 403},
		{del, users + "/scim-read", "", "", 401},
		{del, users + "/scim-none", "admin", "", 404},
		{del, users + "/scim-none", "tok-identities-w", "", 403},
		{del, users + "/admin", "tok-identities-d", "", 403},
		{del, users + "/anonymous", "admin", "", 403},
	}
}

// scimGroupStatusRows covers the six group operations (SCIM-05), admitted
// and refused as the user operations are. The rest are the refusals of
// research 45 SR-05 (a rename), SR-12 (every write to a group with
// administrator privileges), SR-13, SR-14 (a member that names no user)
// and SR-15; a group PATCH answers 204 (SR-15).
func scimGroupStatusRows() []statusCase {
	const (
		list   = "GET /access/api/v1/scim/v2/Groups"
		post   = "POST /access/api/v1/scim/v2/Groups"
		get    = "GET /access/api/v1/scim/v2/Groups/{groupName}"
		put    = "PUT /access/api/v1/scim/v2/Groups/{groupName}"
		patch  = "PATCH /access/api/v1/scim/v2/Groups/{groupName}"
		del    = "DELETE /access/api/v1/scim/v2/Groups/{groupName}"
		groups = "/access/api/v1/scim/v2/Groups"
		read   = groups + "/scim-g-read"
		none   = groups + "/scim-g-none"
		admins = groups + "/" + scimAdminGroup
	)
	group := func(name string, members ...string) string {
		list := make([]string, 0, len(members))
		for _, m := range members {
			list = append(list, `{"value":"`+m+`"}`)
		}
		return `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":"` + name +
			`","members":[` + strings.Join(list, ",") + `]}`
	}
	operations := func(op string) string {
		return `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[` + op + `]}`
	}
	add := operations(`{"op":"add","path":"members","value":[{"value":"scim-read"}]}`)
	describe := operations(`{"op":"replace","path":"description","value":"changed"}`)
	return []statusCase{
		{list, groups, "admin", "", 200},
		{list, groups + "?filter=displayName%20eq%20%22scim-g-read%22&count=1", "tok-identities-r", "", 200},
		{list, groups, "tok-identities-w", "", 403},
		{list, groups, "tok-identities-d", "", 403},
		{list, groups, "user", "", 403},
		{list, groups, "", "", 401},
		{list, groups + "?filter=displayName%20eq", "admin", "", 400},
		{list, groups + "?filter=shoeSize%20eq%209", "tok-identities-r", "", 400},

		{post, groups, "admin", group("scim-g-made-by-admin"), 201},
		{post, groups, "tok-identities-w", group("scim-g-made-by-token", "scim-read"), 201},
		{post, groups, "tok-identities-r", group("scim-g-refused-r"), 403},
		{post, groups, "tok-identities-d", group("scim-g-refused-d"), 403},
		{post, groups, "user", group("scim-g-refused-user"), 403},
		{post, groups, "", group("scim-g-refused-nobody"), 401},
		{post, groups, "tok-identities-w", group("scim-g-read"), 409},
		{post, groups, "admin", `{"members":[]}`, 400},
		{post, groups, "tok-identities-w", group("scim-g-ghosts", "scim-none"), 400},

		{get, read, "admin", "", 200},
		{get, read + "?excludedAttributes=members", "tok-identities-r", "", 200},
		{get, admins, "tok-identities-r", "", 200},
		{get, read, "tok-identities-w", "", 403},
		{get, read, "tok-identities-d", "", 403},
		{get, read, "user", "", 403},
		{get, read, "", "", 401},
		{get, none, "admin", "", 404},
		{get, groups + "/SCIM-G-READ", "tok-identities-r", "", 404},
		{get, none, "tok-identities-w", "", 403},

		{put, groups + "/scim-g-put-admin", "admin", group("scim-g-put-admin"), 200},
		{put, groups + "/scim-g-put-token", "tok-identities-w", group("scim-g-put-token", "scim-read", "user"), 200},
		{put, read, "tok-identities-r", group("scim-g-read"), 403},
		{put, read, "tok-identities-d", group("scim-g-read"), 403},
		{put, read, "user", group("scim-g-read"), 403},
		{put, read, "", group("scim-g-read"), 401},
		{put, none, "admin", group("scim-g-none"), 404},
		{put, none, "tok-identities-r", group("scim-g-none"), 403},
		{put, read, "tok-identities-w", group("scim-g-renamed", "scim-read"), 400},
		{put, read, "tok-identities-w", group("scim-g-read", "scim-none"), 400},
		{put, admins, "tok-identities-w", group(scimAdminGroup, "scim-read"), 403},

		{patch, groups + "/scim-g-patch-admin", "admin", add, 204},
		{patch, groups + "/scim-g-patch-token", "tok-identities-w", operations(`{"op":"remove","path":"members[value eq \"scim-read\"]"}`), 204},
		{patch, read, "tok-identities-r", add, 403},
		{patch, read, "tok-identities-d", add, 403},
		{patch, read, "user", add, 403},
		{patch, read, "", add, 401},
		{patch, none, "admin", add, 404},
		{patch, none, "tok-identities-d", add, 403},
		{patch, read, "tok-identities-w", operations(`{"op":"replace","path":"shoeSize","value":9}`), 400},
		{patch, read, "tok-identities-w", operations(`{"op":"add","path":"members","value":[{"value":"scim-none"}]}`), 400},
		{patch, read, "tok-identities-w", operations(`{"op":"replace","path":"displayName","value":"scim-g-renamed"}`), 400},
		{patch, admins, "tok-identities-w", add, 403},
		{patch, admins, "admin", describe, 403},

		{del, groups + "/scim-g-del-admin", "admin", "", 204},
		{del, groups + "/scim-g-del-token", "tok-identities-d", "", 204},
		{del, read, "tok-identities-r", "", 403},
		{del, read, "tok-identities-w", "", 403},
		{del, read, "user", "", 403},
		{del, read, "", "", 401},
		{del, none, "admin", "", 404},
		{del, none, "tok-identities-w", "", 403},
		{del, admins, "tok-identities-d", "", 403},
	}
}

// scimGroup seeds the group sg-{p} a SCIM matrix row reads, changes or
// deletes, once for each principal, as scimUser does.
func scimGroup(t *testing.T, f *matrixFixture, p string) {
	t.Helper()
	g := accesstest.Group{Name: strings.ToLower("sg-" + p), Realm: "internal"}
	if err := f.db.Groups().Create(context.Background(), g); err != nil && !errors.Is(err, kernel.ErrConflict) {
		t.Fatal(err)
	}
}

// scimUser seeds the user sv-{p} a SCIM matrix row reads, changes or
// deletes, once for each principal: the delete row removes only an allowed
// principal's, and a later row finds the others' still there.
func scimUser(t *testing.T, f *matrixFixture, p string) {
	t.Helper()
	u := accesstest.User{
		Name: strings.ToLower("sv-" + p), Email: "sv@example.com", Realm: "internal", Status: "enabled",
		InternalPasswordDisabled: true,
	}
	if err := f.db.Users().Create(context.Background(), u); err != nil && !errors.Is(err, kernel.ErrConflict) {
		t.Fatal(err)
	}
}
