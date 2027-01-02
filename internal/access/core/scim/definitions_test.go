package scim

import (
	"reflect"
	"testing"
)

// TestUnitSCIMDefinitionsOf: the engine's definitions are the schema
// document's attributes, one for one: the schema id, each name, kind and
// flag, read-only exactly for a readOnly mutability, and the ignored list as
// it was given, copied. An immutable attribute stays writable to the engine,
// which is how a client's unchanged userName is accepted.
func TestUnitSCIMDefinitionsOf(t *testing.T) {
	user, _ := SchemaByID(SchemaUser)
	group, _ := SchemaByID(SchemaGroup)
	ignored := []string{"password", "urn:example:extension"}
	for _, c := range []struct {
		schema Schema
		want   Definitions
	}{
		{user, Definitions{
			Schema: SchemaUser, Ignored: ignored,
			Attributes: []Definition{
				{Name: "userName", Type: KindString},
				{Name: "active", Type: KindBoolean},
				{Name: "externalId", Type: KindString, CaseExact: true},
				{Name: "emails", Type: KindComplex, MultiValued: true, Sub: []Definition{
					{Name: "value", Type: KindString}, {Name: "primary", Type: KindBoolean},
				}},
				{Name: "groups", Type: KindComplex, MultiValued: true, ReadOnly: true, Sub: []Definition{
					{Name: "value", Type: KindString, CaseExact: true, ReadOnly: true},
				}},
			},
		}},
		{group, Definitions{
			Schema: SchemaGroup, Ignored: ignored,
			Attributes: []Definition{
				{Name: "displayName", Type: KindString, CaseExact: true},
				{Name: "description", Type: KindString, CaseExact: true},
				{Name: "externalId", Type: KindString, CaseExact: true},
				{Name: "members", Type: KindComplex, MultiValued: true, Sub: []Definition{
					{Name: "value", Type: KindString}, {Name: "display", Type: KindString, ReadOnly: true},
				}},
			},
		}},
		{
			// The kinds no served schema has yet: a dateTime such as
			// meta.created, an integer and a reference.
			Schema{ID: "urn:example:thing", Attributes: []Attribute{
				{Name: "meta", Type: AttributeComplex, Mutability: MutabilityReadOnly, Sub: []Attribute{
					{Name: "created", Type: "dateTime", Mutability: MutabilityReadOnly},
					{Name: "location", Type: "reference", Mutability: MutabilityReadOnly},
				}},
				{Name: "level", Type: "integer", Mutability: MutabilityReadWrite},
				{Name: "data", Type: "binary", Mutability: MutabilityImmutable},
			}},
			Definitions{
				Schema: "urn:example:thing", Ignored: ignored,
				Attributes: []Definition{
					{Name: "meta", Type: KindComplex, ReadOnly: true, Sub: []Definition{
						{Name: "created", Type: KindDateTime, ReadOnly: true},
						{Name: "location", Type: KindReference, ReadOnly: true},
					}},
					{Name: "level", Type: KindInteger},
					{Name: "data", Type: KindString},
				},
			},
		},
	} {
		got := DefinitionsOf(c.schema, ignored)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("DefinitionsOf(%s):\n got %+v\nwant %+v", c.schema.ID, got, c.want)
		}
	}
	// The list is copied: a caller's later change does not reach it.
	mine := []string{"password"}
	got := DefinitionsOf(user, mine)
	mine[0] = "userName"
	if !got.Ignores("password") || got.Ignores("userName") {
		t.Errorf("the ignored list follows its source: %v", got.Ignored)
	}
	if empty := DefinitionsOf(Schema{ID: "urn:x"}, nil); empty.Attributes != nil || empty.Ignored != nil || empty.Schema != "urn:x" {
		t.Errorf("an empty schema: %+v", empty)
	}
	// The user definitions add id, a common attribute no schema lists, and
	// ignore what SR-06 names.
	defs := userDefinitions()
	if id, ok := defs.Find("ID"); !ok || id.Type != KindString || id.ReadOnly || id.CaseExact {
		t.Errorf("the user id: %+v, %v", id, ok)
	}
	if external, ok := defs.Find("externalid"); !ok || !external.CaseExact || defs.Ignores("externalId") {
		t.Errorf("the user externalId: %+v, %v", external, ok)
	}
	for _, name := range []string{"password", "name", "meta", "schemas", enterpriseUser, enterpriseUser + ":manager"} {
		if !defs.Ignores(name) {
			t.Errorf("the user definitions do not ignore %s", name)
		}
	}
}

// TestUnitSCIMListWindow: startIndex and count as research 45 SR-13 reads
// them, with the default and the cap the service provider configuration
// publishes, and a collector that counts every match while it keeps only the
// window.
func TestUnitSCIMListWindow(t *testing.T) {
	n := func(v int) *int { return &v }
	for _, c := range []struct {
		start, count *int
		wantStart    int
		wantSize     int
	}{
		{nil, nil, 1, DefaultCount},
		{n(0), n(0), 1, 0},
		{n(-5), n(-1), 1, 0},
		{n(1), n(1), 1, 1},
		{n(7), n(MaxCount), 7, MaxCount},
		{n(7), n(MaxCount + 1), 7, MaxCount},
	} {
		start, size := ListRequest{StartIndex: c.start, Count: c.count}.window()
		if start != c.wantStart || size != c.wantSize {
			t.Errorf("window(%v, %v) = %d, %d; want %d, %d", c.start, c.count, start, size, c.wantStart, c.wantSize)
		}
	}
	if DefaultCount != 100 || MaxCount != 1000 {
		t.Errorf("the default and the cap are %d and %d, not SR-13's 100 and 1000", DefaultCount, MaxCount)
	}
	for _, c := range []struct {
		start, count, matches int
		want                  []int
	}{
		{1, 2, 5, []int{1, 2}},
		{4, 2, 5, []int{4, 5}},
		{5, 2, 5, []int{5}},
		{6, 2, 5, []int{}},
		{1, 0, 5, []int{}},
		{1, 9, 0, []int{}},
	} {
		col := newCollector(ListRequest{StartIndex: n(c.start), Count: n(c.count)})
		built := 0
		for i := 1; i <= c.matches; i++ {
			col.add(func() Resource { built++; return Resource{"n": i} })
		}
		res := col.result()
		got := []int{}
		for _, r := range res.Resources {
			got = append(got, r["n"].(int)) //nolint:forcetypeassert // built above
		}
		if !reflect.DeepEqual(got, c.want) || res.TotalResults != c.matches || res.StartIndex != c.start ||
			res.ItemsPerPage != len(c.want) || built != len(c.want) {
			t.Errorf("start %d count %d over %d: %+v, built %d", c.start, c.count, c.matches, res, built)
		}
	}
	for names, want := range map[string]bool{"groups": true, "GROUPS": true, "members, groups": true, "members": false, "": false} {
		var list []string
		if names != "" {
			list = []string{names}
			if a, b, ok := cut(names); ok {
				list = []string{a, b}
			}
		}
		if got := excludes(list, "groups"); got != want {
			t.Errorf("excludes(%q) = %v, want %v", names, got, want)
		}
	}
}

func cut(s string) (a, b string, ok bool) {
	for i := range s {
		if s[i] == ',' {
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}
