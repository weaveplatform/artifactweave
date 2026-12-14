package app

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/google/go-cmp/cmp"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
)

// TestAccAccessPermissionPayloadMatchesBundledSchema asserts properties explicitly
// because OpenAPI accepts undeclared fields by default.
func TestAccAccessPermissionPayloadMatchesBundledSchema(t *testing.T) {
	spec := loadSpec(t, "access.openapi.yaml")
	const path = "/api/v2/permissions"
	post := spec.Paths.Value(path).Post
	get := spec.Paths.Value(path + "/{permissionName}").Get
	create := post.RequestBody.Value.Content.Get("application/json").Schema.Value

	world := newIdentityWorld(t)
	if err := world.db.Users().Create(t.Context(), accesstest.User{Name: "permission-user", PasswordHash: cheapHash}); err != nil {
		t.Fatal(err)
	}
	admin := basic("admin", "pw")
	const name = "schema-contract"
	const input = `{
		"name":"schema-contract",
		"description":"Populated permission description",
		"resources":{
			"destination":{
				"actions":{"users":{"permission-user":["EXECUTE"]},"groups":{"readers":["READ"]}},
				"targets":{"site/eu-*":{"include_patterns":["site/eu-*"],"exclude_patterns":["site/eu-internal"]}}
			},
			"pipeline_source":{
				"actions":{"users":{"permission-user":["READ"]},"groups":{"readers":["WRITE"]}},
				"targets":{"source":{"include_patterns":["org/**"],"exclude_patterns":["org/private/**"]}}
			}
		}
	}`
	want := decodeObject(t, input)
	t.Run("POST request", func(t *testing.T) {
		checkAccessPermissionFields(t, create)
		if err := create.VisitJSON(want, openapi3.VisitAsRequest()); err != nil {
			t.Fatal(err)
		}
		t.Log("populated POST request validated against the bundled create schema")
	})

	for _, tc := range []struct {
		method, path, input string
		operation           *openapi3.Operation
		status              int
	}{
		{http.MethodPost, permAcc, input, post, http.StatusCreated},
		{http.MethodGet, permAcc + "/" + name, "", get, http.StatusOK},
	} {
		t.Run(tc.method+" response", func(t *testing.T) {
			var body map[string]any
			world.call(t, tc.method, tc.path, admin, tc.input, tc.status, &body)
			t.Logf("%s %s returned %d", tc.method, tc.path, tc.status)
			if diff := cmp.Diff(want, body); diff != "" {
				t.Errorf("permission payload (-want +got):\n%s", diff)
			}
			schema := tc.operation.Responses.Status(tc.status).Value.Content.Get("application/json").Schema.Value
			checkAccessPermissionFields(t, schema)
			if err := schema.VisitJSON(body, openapi3.VisitAsResponse()); err != nil {
				t.Fatal(err)
			}
		})
	}

	t.Run("optional fields", func(t *testing.T) {
		const minimal = `{"name":"schema-minimal"}`
		if err := create.VisitJSON(decodeObject(t, minimal), openapi3.VisitAsRequest()); err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		world.call(t, http.MethodPost, permAcc, admin, minimal, http.StatusCreated, &body)
		want := decodeObject(t, `{"name":"schema-minimal","resources":{}}`)
		if diff := cmp.Diff(want, body); diff != "" {
			t.Errorf("minimal permission payload (-want +got):\n%s", diff)
		}
	})

	t.Run("authorization before resource decoding", func(t *testing.T) {
		for _, section := range []string{"destination", "pipeline_source"} {
			t.Run(section, func(t *testing.T) {
				malformed := `{"name":"malformed","resources":{"` + section + `":{"targets":"invalid"}}}`
				user := basic("permission-user", "pw")
				world.call(t, http.MethodPost, permAcc, user, malformed, http.StatusForbidden, nil)

				var body struct {
					Errors []struct{ Message string }
				}
				world.call(t, http.MethodPost, permAcc, admin, malformed, http.StatusBadRequest, &body)
				if len(body.Errors) != 1 || !strings.HasPrefix(body.Errors[0].Message, "the permission is not valid JSON") {
					t.Errorf("expected the permission decoder's error, got %v", body)
				}
			})
		}
	})
}

func checkAccessPermissionFields(t *testing.T, schema *openapi3.Schema) {
	t.Helper()
	desc := schema.Properties["description"]
	if desc == nil || !desc.Value.Type.Is("string") || slices.Contains(schema.Required, "description") {
		t.Error("schema must declare description as an optional string")
	}
	ref := schema.Properties["resources"]
	if ref == nil {
		t.Fatal("schema must declare resources")
	}
	resources := ref.Value
	for _, name := range []string{"destination", "pipeline_source"} {
		section := resources.Properties[name]
		if section == nil || !slices.ContainsFunc(section.Value.AllOf, func(ref *openapi3.SchemaRef) bool {
			return ref.Ref == "#/components/schemas/PermissionResource"
		}) || slices.Contains(resources.Required, name) {
			t.Errorf("schema must declare resources.%s as an optional PermissionResource", name)
		}
	}
}
