package app

import (
	"encoding/json"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/google/go-cmp/cmp"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
)

const domainJSON = "application/json"

// TestUnitDomainConvertersMatchBundledSchemas covers the current wire
// converters and projections in decision 0020 against the operation that
// carries each shape.
func TestUnitDomainConvertersMatchBundledSchemas(t *testing.T) {
	art := loadSpec(t, "artifactory.openapi.yaml")
	access := loadSpec(t, "access.openapi.yaml")
	t.Run("permissions", func(t *testing.T) { domainPermissions(t, art, access) })
	t.Run("identities", func(t *testing.T) { domainIdentities(t, art, access) })
	t.Run("repositories", func(t *testing.T) { domainRepositories(t, art) })
	t.Run("storage", func(t *testing.T) { domainStorage(t, art) })
}

type domainRead struct {
	doc         *openapi3.T
	path, media string
}

func (d domainRead) schema(t *testing.T) *openapi3.Schema {
	t.Helper()
	op := d.doc.Paths.Value(d.path).Get
	return op.Responses.Status(http.StatusOK).Value.Content.Get(d.media).Schema.Value
}

// json checks the live route, then selects its declared schema using the
// response media type. It also checks that the operation selected the
// media type that identifies the expected projection.
func (d domainRead) json(t *testing.T, h http.Handler, url, as string) map[string]any {
	t.Helper()
	creds := basic(as, "pw")
	creds["Accept"] = d.media
	rec := do(t, h, http.MethodGet, url, creds, "")
	wantStatus(t, rec, http.StatusOK)
	op := d.doc.Paths.Value(d.path).Get
	if issues := declaredAnswer(op, rec); len(issues) != 0 {
		t.Fatalf("%s: %v", url, issues)
	}
	media, _, err := mime.ParseMediaType(rec.Header().Get("Content-Type"))
	if err != nil || !strings.EqualFold(media, d.media) {
		t.Fatalf("Content-Type = %q, want %q (error %v)", media, d.media, err)
	}
	body := decodeObject(t, rec.Body.String())
	assertDomainSchema(t, d.schema(t), body)
	return body
}

func domainJSONBody(t *testing.T, wireValue any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(wireValue)
	if err != nil {
		t.Fatal(err)
	}
	return decodeObject(t, string(raw))
}

func reparseDomainWire[W any](t *testing.T, value W) W {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var parsed W
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	return parsed
}

func assertDomainSchema(t *testing.T, schema *openapi3.Schema, body map[string]any) {
	t.Helper()
	if err := schema.VisitJSON(body, openapi3.VisitAsResponse()); err != nil {
		t.Fatal(err)
	}
	assertDomainDeclarations(t, schema, body, "$")
}

// A schema's default additionalProperties policy accepts undeclared fields.
// Walk the populated document so that removing or renaming an optional field
// breaks the proof. Follow the matching oneOf view, allOf wrappers and
// declared map value types.
func assertDomainDeclarations(t *testing.T, schema *openapi3.Schema, value any, path string) {
	t.Helper()
	for _, ref := range schema.OneOf {
		if ref.Value.VisitJSON(value, openapi3.VisitAsResponse()) == nil {
			assertDomainDeclarations(t, ref.Value, value, path)
			return
		}
	}
	switch value := value.(type) {
	case map[string]any:
		for key, child := range value {
			childPath := path + "." + key
			field, ok := declaredDomainField(schema, key)
			if !ok {
				t.Errorf("bundled schema leaves populated field %s undeclared", childPath)
			} else if field != nil {
				assertDomainDeclarations(t, field, child, childPath)
			}
		}
	case []any:
		if schema.Items != nil {
			for i, child := range value {
				assertDomainDeclarations(t, schema.Items.Value, child, path+"["+strconv.Itoa(i)+"]")
			}
		}
	}
}

func declaredDomainField(schema *openapi3.Schema, key string) (*openapi3.Schema, bool) {
	if ref := schema.Properties[key]; ref != nil {
		return ref.Value, true
	}
	for _, ref := range schema.AllOf {
		if field, ok := declaredDomainField(ref.Value, key); ok {
			return field, true
		}
	}
	if ref := schema.AdditionalProperties.Schema; ref != nil {
		return ref.Value, true
	}
	return nil, schema.AdditionalProperties.Has != nil && *schema.AdditionalProperties.Has
}

func sameDomainValue(t *testing.T, want, got any) {
	t.Helper()
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("projection (-want +got):\n%s", diff)
	}
}

func mustDomainValue[T any](t *testing.T, value T, err error) T {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func domainPermissions(t *testing.T, art, access *openapi3.T) {
	const name = "contract-permission"
	permission := accesstest.Permission{Name: name, Resources: map[accessapi.ResourceType]accesstest.Resource{}}
	resource := func(key string) accesstest.Resource {
		return accesstest.Resource{
			Actions: accesstest.Grants{
				Users:  map[string]accessapi.Actions{"admin": accessapi.ActionRead | accessapi.ActionScan | accessapi.ActionExecute},
				Groups: map[string]accessapi.Actions{"readers": accessapi.ActionAnnotate | accessapi.ActionWrite | accessapi.ActionDelete | accessapi.ActionManage},
			},
			Targets: map[string]accesstest.Target{
				key: {Include: []string{"org/**", "com/**"}, Exclude: []string{"**/*.tmp"}},
			},
		}
	}
	world := newIdentityWorld(t)
	permission.Resources[accessapi.ResourceArtifact] = resource("ANY LOCAL")
	t.Run("PermissionToV1_PermissionTarget", func(t *testing.T) {
		read := domainRead{art, "/api/security/permissions/{permissionTargetName}", domainJSON}
		doc, err := accesstest.PermissionToV1(permission)
		got := domainJSONBody(t, mustDomainValue(t, doc, err))
		want := decodeObject(
			t,
			`{"name":"contract-permission","includesPattern":"org/**,com/**","excludesPattern":"**/*.tmp","repositories":["ANY LOCAL"],"principals":{"users":{"admin":["r","mxm","x"]},"groups":{"readers":["n","w","d","m"]}}}`,
		)
		sameDomainValue(t, want, got)
		assertDomainSchema(t, read.schema(t), got)
		back, err := accesstest.PermissionFromV1(reparseDomainWire(t, doc))
		sameDomainValue(t, permission, mustDomainValue(t, back, err))
	})
	permission.Resources[accessapi.ResourceBuild] = resource(accessapi.BuildInfoRepository)
	permission.Resources[accessapi.ResourceReleaseBundle] = resource(accessapi.ReleaseBundlesRepository)
	t.Run("PermissionToV2_PermissionTargetV2", func(t *testing.T) {
		read := domainRead{art, "/api/v2/security/permissions/{permissionTargetName}", domainJSON}
		doc, err := accesstest.PermissionToV2(permission)
		got := domainJSONBody(t, mustDomainValue(t, doc, err))
		section := func(repo string) map[string]any {
			v := decodeObject(
				t,
				`{"include-patterns":["org/**","com/**"],"exclude-patterns":["**/*.tmp"],"actions":{"users":{"admin":["read","managedXrayMeta","distribute"]},"groups":{"readers":["annotate","write","delete","manage"]}}}`,
			)
			v["repositories"] = []any{repo}
			return v
		}
		want := map[string]any{"name": name, "repo": section("ANY LOCAL"), "build": section("artifactory-build-info"), "releaseBundle": section("release-bundles")}
		sameDomainValue(t, want, got)
		assertDomainSchema(t, read.schema(t), got)
		back, err := accesstest.PermissionFromV2(reparseDomainWire(t, doc))
		sameDomainValue(t, permission, mustDomainValue(t, back, err))
	})
	permission.Description = "Populated permission"
	permission.Resources[accessapi.ResourceDestination] = resource("site/eu-*")
	permission.Resources[accessapi.ResourcePipelineSource] = resource("pipeline")
	t.Run("PermissionToAccess_PermissionDetails", func(t *testing.T) {
		read := domainRead{access, "/api/v2/permissions/{permissionName}", domainJSON}
		doc := accesstest.PermissionToAccess(permission)
		got := domainJSONBody(t, doc)
		section := func(target string) map[string]any {
			return map[string]any{
				"actions": decodeObject(t, `{"users":{"admin":["READ","SCAN","EXECUTE"]},"groups":{"readers":["ANNOTATE","WRITE","DELETE","MANAGE"]}}`),
				"targets": map[string]any{target: decodeObject(t, `{"include_patterns":["org/**","com/**"],"exclude_patterns":["**/*.tmp"]}`)},
			}
		}
		want := map[string]any{
			"name": name, "description": "Populated permission",
			"resources": map[string]any{
				"artifact": section("ANY LOCAL"), "build": section("artifactory-build-info"),
				"release_bundle": section("release-bundles"), "destination": section("site/eu-*"),
				"pipeline_source": section("pipeline"),
			},
		}
		sameDomainValue(t, want, got)
		assertDomainSchema(t, read.schema(t), got)
		back, err := accesstest.PermissionFromAccess(reparseDomainWire(t, doc))
		sameDomainValue(t, permission, mustDomainValue(t, back, err))
	})
	if err := world.db.Permissions().Create(t.Context(), permission); err != nil {
		t.Fatal(err)
	}
	t.Run("live_permission_details", func(t *testing.T) {
		v1, err := accesstest.PermissionToV1(permission)
		mustDomainValue(t, v1, err)
		v2, err := accesstest.PermissionToV2(permission)
		mustDomainValue(t, v2, err)
		for _, tc := range []struct {
			name  string
			read  domainRead
			url   string
			value any
		}{
			{
				"PermissionTarget",
				domainRead{art, "/api/security/permissions/{permissionTargetName}", domainJSON},
				"/artifactory/api/security/permissions/" + name, v1,
			},
			{
				"PermissionTargetV2",
				domainRead{art, "/api/v2/security/permissions/{permissionTargetName}", domainJSON},
				"/artifactory/api/v2/security/permissions/" + name, v2,
			},
			{
				"PermissionDetails",
				domainRead{access, "/api/v2/permissions/{permissionName}", domainJSON},
				"/access/api/v2/permissions/" + name, accesstest.PermissionToAccess(permission),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				live := tc.read.json(t, world.h, tc.url, "admin")
				sameDomainValue(t, domainJSONBody(t, tc.value), live)
			})
		}
	})
}

func domainIdentities(t *testing.T, art, access *openapi3.T) {
	const password = "write-only-dummy"
	const legacyUserJSON = `{"name":"contract-user","email":"contract-user@example.test","admin":false,"profileUpdatable":true,"disableUIAccess":true,"internalPasswordDisabled":true,"groups":["contract-group"],"realm":"ldap","lastLoggedIn":"2026-01-02T03:04:05.456Z","status":"LOCKED","mfaStatus":"NONE","policyViewer":true,"policyManager":true,"watchManager":true,"reportsManager":true}`
	const accessUserJSON = `{"username":"contract-user","email":"contract-user@example.test","admin":false,"effective_admin":true,"profile_updatable":true,"disable_ui_access":true,"internal_password_disabled":true,"groups":["contract-group"],"realm":"ldap","last_logged_in":"2026-01-02T03:04:05.456Z","status":"locked","policy_viewer":true,"policy_manager":true,"watch_manager":true,"reports_manager":true,"resources_manager":true,"manage_webhook":true,"platform_auditor":true}`
	const legacyGroupJSON = `{"name":"contract-group","description":"Populated group","autoJoin":true,"adminPrivileges":true,"realm":"ldap","realmAttributes":"dn=contract","userNames":["contract-user"],"watchManager":true,"policyManager":true,"reportsManager":true}`
	const accessGroupJSON = `{"name":"contract-group","description":"Populated group","auto_join":true,"admin_privileges":true,"realm":"ldap","realm_attributes":"dn=contract","external_id":"external-contract","members":["contract-user"],"watch_manager":true,"policy_manager":true,"reports_manager":true,"policy_viewer":true,"manage_resources":true,"manage_webhook":true}`
	legacyUser := accesstest.User{
		Name: "contract-user", Email: "contract-user@example.test", Groups: []string{"contract-group"},
		ProfileUpdatable: true, InternalPasswordDisabled: true, DisableUIAccess: true,
		Realm: "ldap", Status: accesstest.UserLocked, MFA: "NONE",
		LastLoggedIn: time.Date(2026, 1, 2, 3, 4, 5, 456_000_000, time.UTC),
		Roles:        accesstest.RoleFlags{WatchManager: true, PolicyViewer: true, PolicyManager: true, ReportsManager: true},
	}
	user := legacyUser
	user.Roles.ResourcesManager, user.Roles.ManageWebhook, user.Roles.PlatformAuditor = true, true, true
	legacyGroup := accesstest.Group{
		Name: "contract-group", Description: "Populated group", AutoJoin: true, AdminPrivileges: true,
		Realm: "ldap", RealmAttributes: "dn=contract", Members: []string{"contract-user"},
		Roles: accesstest.RoleFlags{WatchManager: true, PolicyManager: true, ReportsManager: true},
	}
	group := legacyGroup
	group.ExternalID = "external-contract"
	group.Roles.PolicyViewer, group.Roles.ResourcesManager, group.Roles.ManageWebhook = true, true, true

	world := newIdentityWorld(t)
	// The user stores the membership, so seed the group without the member first.
	storedGroup, storedUser := group, user
	storedGroup.Members, storedUser.PasswordHash = nil, cheapHash
	if err := world.db.Groups().Create(t.Context(), storedGroup); err != nil {
		t.Fatal(err)
	}
	if err := world.db.Users().Create(t.Context(), storedUser); err != nil {
		t.Fatal(err)
	}

	legacyUserRead := domainRead{art, "/api/security/users/{userName}", domainJSON}
	accessUserRead := domainRead{access, "/api/v2/users/{username}", domainJSON}
	legacyGroupRead := domainRead{art, "/api/security/groups/{groupName}", domainJSON}
	accessGroupRead := domainRead{access, "/api/v2/groups/{name}", domainJSON}

	t.Run("UserToLegacy_UserConfiguration", func(t *testing.T) {
		projected := accesstest.UserToLegacy(user)
		assertIdentityConverter(t, legacyUserRead, projected, legacyUserJSON)
		projected.Password = password
		back, err := accesstest.UserFromLegacy(reparseDomainWire(t, projected))
		sameDomainValue(t, legacyUser, mustDomainValue(t, back, err))
		assertWriteOnlyPassword(
			t,
			legacyUserRead.doc.Paths.Value(legacyUserRead.path).Put,
			`{"name":"contract-user","email":"contract-user@example.test","password":"write-only-dummy"}`,
		)
	})
	t.Run("UserToAccess_UserDetails", func(t *testing.T) {
		projected := accesstest.UserToAccess(user, true)
		assertIdentityConverter(t, accessUserRead, projected, accessUserJSON)
		projected.Password = password
		back, err := accesstest.UserFromAccess(reparseDomainWire(t, projected))
		sameDomainValue(t, user, mustDomainValue(t, back, err))
		assertWriteOnlyPassword(t, access.Paths.Value("/api/v2/users").Post, `{"username":"contract-user","email":"contract-user@example.test","password":"write-only-dummy"}`)
	})
	t.Run("GroupToLegacy_GroupConfiguration", func(t *testing.T) {
		projected := accesstest.GroupToLegacy(group)
		assertIdentityConverter(t, legacyGroupRead, projected, legacyGroupJSON)
		sameDomainValue(t, legacyGroup, accesstest.GroupFromLegacy(reparseDomainWire(t, projected)))
	})
	t.Run("GroupToAccess_GroupDetails", func(t *testing.T) {
		projected := accesstest.GroupToAccess(group)
		assertIdentityConverter(t, accessGroupRead, projected, accessGroupJSON)
		sameDomainValue(t, group, accesstest.GroupFromAccess(reparseDomainWire(t, projected)))
	})
	for _, tc := range []struct {
		name, url, want string
		read            domainRead
	}{
		{"live_UserConfiguration", "/artifactory/api/security/users/contract-user", legacyUserJSON, legacyUserRead},
		{"live_UserDetails", "/access/api/v2/users/contract-user", accessUserJSON, accessUserRead},
		{"live_GroupConfiguration", "/artifactory/api/security/groups/contract-group?includeUsers=true", legacyGroupJSON, legacyGroupRead},
		{"live_GroupDetails", "/access/api/v2/groups/contract-group", accessGroupJSON, accessGroupRead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.read.json(t, world.h, tc.url, "admin")
			sameDomainValue(t, decodeObject(t, tc.want), got)
		})
	}
}

func assertIdentityConverter(t *testing.T, read domainRead, value any, want string) {
	t.Helper()
	got := domainJSONBody(t, value)
	sameDomainValue(t, decodeObject(t, want), got)
	assertDomainSchema(t, read.schema(t), got)
}

func assertWriteOnlyPassword(t *testing.T, op *openapi3.Operation, input string) {
	t.Helper()
	schema := op.RequestBody.Value.Content.Get(domainJSON).Schema.Value
	password, declared := declaredDomainField(schema, "password")
	if !declared || password == nil || !password.WriteOnly {
		t.Fatal("the create operation must declare password as write-only")
	}
	if err := schema.VisitJSON(decodeObject(t, input), openapi3.VisitAsRequest()); err != nil {
		t.Error(err)
	}
}
