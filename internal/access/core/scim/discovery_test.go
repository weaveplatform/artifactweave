package scim

import (
	"reflect"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitSCIMDiscoveryContent: the capabilities are the ones research 45
// SR-16 fixes (P22 ruling R2), the advertised maximum is the enforced one,
// and each resource type names a schema that Schemas serves.
func TestUnitSCIMDiscoveryContent(t *testing.T) {
	c := ServiceProviderConfig()
	if !c.Patch || !c.Filter || c.Bulk || c.ChangePassword || c.Sort || c.ETag {
		t.Errorf("capabilities %+v, want patch and filter alone", c)
	}
	if c.MaxResults != MaxCount || MaxCount != kernel.MaxLimit || DefaultCount != kernel.DefaultLimit {
		t.Errorf("maxResults %d, MaxCount %d, DefaultCount %d: want the kernel's page values", c.MaxResults, MaxCount, DefaultCount)
	}
	if c.BulkMaxOperations != 0 || c.BulkMaxPayloadSize != 0 {
		t.Errorf("bulk limits %d and %d, want 0", c.BulkMaxOperations, c.BulkMaxPayloadSize)
	}
	if len(c.Schemes) != 1 || c.Schemes[0].Type != "oauthbearertoken" || !c.Schemes[0].Primary {
		t.Errorf("schemes %+v, want the one primary bearer scheme", c.Schemes)
	}
	types := ResourceTypes()
	if len(types) != 2 || types[0].ID != "User" || types[0].Endpoint != "/Users" ||
		types[1].ID != "Group" || types[1].Endpoint != "/Groups" {
		t.Fatalf("resource types %+v", types)
	}
	for _, rt := range types {
		s, ok := SchemaByID(rt.Schema)
		if !ok || s.Name != rt.ID {
			t.Errorf("resource type %s names schema %q, which Schemas does not serve as %s", rt.ID, rt.Schema, rt.ID)
		}
	}
}

// TestUnitSCIMSchemas: the definitions say what the server does with each
// attribute (research 45 SR-06 and SR-14): the names are immutable and
// always returned, memberships of a user are read-only, and only a complex
// attribute has sub-attributes.
func TestUnitSCIMSchemas(t *testing.T) {
	schemas := Schemas()
	if len(schemas) != 2 || schemas[0].ID != SchemaUser || schemas[1].ID != SchemaGroup {
		t.Fatalf("schemas %+v", schemas)
	}
	if _, ok := SchemaByID("urn:example:none"); ok {
		t.Error("an unknown id is served")
	}
	if _, ok := SchemaByID(""); ok {
		t.Error("the empty id is served")
	}
	find := func(attrs []Attribute, name string) Attribute {
		t.Helper()
		for _, a := range attrs {
			if a.Name == name {
				return a
			}
		}
		t.Fatalf("no attribute %s", name)
		return Attribute{}
	}
	user, group := schemas[0], schemas[1]
	for _, c := range []struct {
		schema Schema
		name   string
		want   Attribute
	}{
		{user, "userName", Attribute{Type: AttributeString, Required: true, Mutability: MutabilityImmutable, Returned: ReturnedAlways, Uniqueness: UniquenessServer}},
		{user, "active", Attribute{Type: AttributeBoolean, Mutability: MutabilityReadWrite, Returned: ReturnedDefault, Uniqueness: UniquenessNone}},
		{user, "externalId", Attribute{Type: AttributeString, CaseExact: true, Mutability: MutabilityReadWrite, Returned: ReturnedDefault, Uniqueness: UniquenessNone}},
		{user, "emails", Attribute{Type: AttributeComplex, MultiValued: true, Mutability: MutabilityReadWrite, Returned: ReturnedDefault, Uniqueness: UniquenessNone}},
		{user, "groups", Attribute{Type: AttributeComplex, MultiValued: true, Mutability: MutabilityReadOnly, Returned: ReturnedDefault, Uniqueness: UniquenessNone}},
		{group, "displayName", Attribute{Type: AttributeString, Required: true, CaseExact: true, Mutability: MutabilityImmutable, Returned: ReturnedAlways, Uniqueness: UniquenessServer}},
		{group, "description", Attribute{Type: AttributeString, CaseExact: true, Mutability: MutabilityReadWrite, Returned: ReturnedDefault, Uniqueness: UniquenessNone}},
		{group, "externalId", Attribute{Type: AttributeString, CaseExact: true, Mutability: MutabilityReadWrite, Returned: ReturnedDefault, Uniqueness: UniquenessNone}},
		{group, "members", Attribute{Type: AttributeComplex, MultiValued: true, Mutability: MutabilityReadWrite, Returned: ReturnedDefault, Uniqueness: UniquenessNone}},
	} {
		got := find(c.schema.Attributes, c.name)
		if (got.Type == AttributeComplex) != (len(got.Sub) > 0) {
			t.Errorf("%s.%s: type %s with %d sub-attributes", c.schema.Name, c.name, got.Type, len(got.Sub))
		}
		if got.Description == "" {
			t.Errorf("%s.%s has no description", c.schema.Name, c.name)
		}
		got.Name, got.Description, got.Sub = "", "", nil
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s.%s = %+v, want %+v", c.schema.Name, c.name, got, c.want)
		}
	}
	if n := len(user.Attributes); n != 5 {
		t.Errorf("User has %d attributes, want the five the server stores or returns", n)
	}
	if n := len(group.Attributes); n != 4 {
		t.Errorf("Group has %d attributes, want four", n)
	}
	value := find(find(group.Attributes, "members").Sub, "value")
	if !value.Required || value.Mutability != MutabilityImmutable {
		t.Errorf("members.value = %+v, want required and immutable", value)
	}
	if display := find(find(group.Attributes, "members").Sub, "display"); display.Mutability != MutabilityReadOnly {
		t.Errorf("members.display = %+v, want readOnly", display)
	}
	if v := find(find(user.Attributes, "emails").Sub, "value"); !v.Required {
		t.Errorf("emails.value = %+v, want required", v)
	}
	find(find(user.Attributes, "emails").Sub, "primary")
	if v := find(find(user.Attributes, "groups").Sub, "value"); !v.CaseExact || v.Mutability != MutabilityReadOnly {
		t.Errorf("groups.value = %+v, want caseExact and readOnly", v)
	}
}
