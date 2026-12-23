package access_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/scim"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitModuleSCIMBinding: the module binds the SCIM contract whenever it
// has an authenticator, and the binding hands through what access/core/scim
// decides: its admission and each discovery document, attribute for
// attribute.
func TestUnitModuleSCIMBinding(t *testing.T) {
	w := newWorld(t)
	s := w.api.SCIM
	if s == nil {
		t.Fatal("the SCIM contract is unbound in a module with an authenticator")
	}
	ctx := t.Context()
	if err := s.Authorize(ctx, kernel.ScopeRead); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Errorf("no caller: %v, want ErrUnauthenticated", err)
	}
	admin := kernel.WithPrincipal(ctx, kernel.Principal{Name: "root", Admin: true})
	if err := s.Authorize(admin, kernel.ScopeDelete); err != nil {
		t.Errorf("an administrator: %v", err)
	}
	ann := kernel.WithPrincipal(ctx, kernel.Principal{Name: "ann", Groups: []string{"readers"}})
	if err := s.Authorize(ann, kernel.ScopeRead); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("a user without the scope: %v, want ErrForbidden", err)
	}
	// SCIMOf without its bindings refuses instead of admitting.
	if err := access.SCIMOf(w.st, nil, nil).Authorize(admin, kernel.ScopeRead); !errors.Is(err, kernel.ErrStore) {
		t.Errorf("an unbound authority: %v, want ErrStore", err)
	}

	c, want := s.ServiceProviderConfig(), scim.ServiceProviderConfig()
	if c.Patch != want.Patch || c.Bulk != want.Bulk || c.Filter != want.Filter || c.ChangePassword != want.ChangePassword ||
		c.Sort != want.Sort || c.ETag != want.ETag || c.MaxResults != want.MaxResults ||
		c.BulkMaxOperations != want.BulkMaxOperations || c.BulkMaxPayloadSize != want.BulkMaxPayloadSize ||
		len(c.Schemes) != len(want.Schemes) || c.Schemes[0] != accessapi.SCIMAuthenticationScheme(want.Schemes[0]) {
		t.Errorf("service provider configuration %+v, want the core's %+v", c, want)
	}
	types := s.ResourceTypes()
	for i, rt := range scim.ResourceTypes() {
		if types[i] != accessapi.SCIMResourceType(rt) {
			t.Errorf("resource type %d: %+v, want %+v", i, types[i], rt)
		}
	}
	// The contract's attribute has the core's fields in the core's order, so
	// a field one side gains and the binding forgets fails here.
	var same func(got []accessapi.SCIMAttribute, want []scim.Attribute) bool
	same = func(got []accessapi.SCIMAttribute, want []scim.Attribute) bool {
		if len(got) != len(want) {
			return false
		}
		for i := range want {
			g, w := reflect.ValueOf(got[i]), reflect.ValueOf(want[i])
			if g.NumField() != w.NumField() {
				return false
			}
			for f := range w.NumField() {
				if w.Type().Field(f).Name == "Sub" {
					continue
				}
				if !reflect.DeepEqual(g.Field(f).Interface(), w.Field(f).Interface()) {
					return false
				}
			}
			if !same(got[i].Sub, want[i].Sub) {
				return false
			}
		}
		return true
	}
	schemas := s.Schemas()
	for i, sc := range scim.Schemas() {
		got := schemas[i]
		if got.ID != sc.ID || got.Name != sc.Name || got.Description != sc.Description || !same(got.Attributes, sc.Attributes) {
			t.Errorf("schema %s: %+v, want the core's %+v", sc.ID, got, sc)
		}
		one, ok := s.Schema(sc.ID)
		if !ok || !reflect.DeepEqual(one, got) {
			t.Errorf("Schema(%s) = %+v, %v; want the listed definition", sc.ID, one, ok)
		}
	}
	if len(types) != 2 || len(schemas) != 2 {
		t.Errorf("%d resource types and %d schemas, want two of each", len(types), len(schemas))
	}
	if _, ok := s.Schema("urn:example:none"); ok {
		t.Error("an unknown schema id is served")
	}
}
