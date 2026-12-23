package scim_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/scim"
)

// operations reads a PATCH request's Operations array from JSON.
func operations(t testing.TB, src string) []scim.Operation {
	t.Helper()
	var raw []struct {
		Op    string `json:"op"`
		Path  string `json:"path"`
		Value any    `json:"value"`
	}
	if err := json.Unmarshal([]byte(src), &raw); err != nil {
		t.Fatalf("operations %s: %v", src, err)
	}
	ops := make([]scim.Operation, len(raw))
	for i, o := range raw {
		ops[i] = scim.Operation{Op: o.Op, Path: o.Path, Value: o.Value}
	}
	return ops
}

const patchBase = `{"userName":"alice","displayName":"Alice A","active":true,"level":3,
	"name":{"givenName":"Alice"},
	"emails":[{"value":"alice@example.com","type":"work","primary":true},{"value":"a@home.example","type":"home"}],
	"members":[{"value":"bob","display":"bob"},{"value":"carol","display":"carol"}],
	"tags":["Blue"]}`

// with is patchBase with the named top-level attributes replaced, and
// removed where the replacement is null.
func with(t testing.TB, changes string) scim.Resource {
	t.Helper()
	r := decode(t, patchBase)
	for k, v := range decode(t, changes) {
		if v == nil {
			delete(r, k)
			continue
		}
		r[k] = v
	}
	return r
}

// patchCases are the accepted forms, each with the attributes of patchBase
// it changes. The fuzz target seeds from them.
var patchCases = []struct {
	name, ops, want string
	touches         []string
}{
	{
		"SR-17 replace with a simple path", `[{"op":"replace","path":"active","value":false}]`,
		`{"active":false}`,
		[]string{"active"},
	},
	{
		"SR-17 add with a simple path", `[{"op":"add","path":"displayName","value":"Team"}]`,
		`{"displayName":"Team"}`,
		[]string{"displayName"},
	},
	{
		"SR-17 operation names in capitals", `[{"op":"Replace","path":"active","value":false},{"op":"ADD","path":"level","value":4}]`,
		`{"active":false,"level":4}`,
		[]string{"active", "level"},
	},
	{
		"SR-17 a path in another case", `[{"op":"replace","path":"ACTIVE","value":false}]`,
		`{"active":false}`,
		[]string{"active"},
	},
	{
		"SR-17 pathless replace with a value object", `[{"op":"replace","value":{"active":false}}]`,
		`{"active":false}`,
		[]string{"active"},
	},
	{
		"SR-17 pathless add with keys in another case", `[{"op":"add","value":{"ACTIVE":false,"DisplayName":"Team"}}]`,
		`{"active":false,"displayName":"Team"}`,
		[]string{"active", "displayName"},
	},
	{
		"SR-17 pathless replace whose keys are paths",
		`[{"op":"Replace","value":{"name.givenName":"Al","emails[type eq \"work\"].value":"al@example.com"}}]`,
		`{"name":{"givenName":"Al"},"emails":[{"value":"al@example.com","type":"work","primary":true},{"value":"a@home.example","type":"home"}]}`,
		[]string{"name", "emails"},
	},
	{
		"SR-17 a key prefixed with the resource's schema URN", `[{"op":"replace","value":{"` + fixtureSchema + `:active":false}}]`,
		`{"active":false}`,
		[]string{"active"},
	},
	{
		"SR-17 value path with a sub-attribute, replace", `[{"op":"replace","path":"emails[type eq \"work\"].value","value":"new@example.com"}]`,
		`{"emails":[{"value":"new@example.com","type":"work","primary":true},{"value":"a@home.example","type":"home"}]}`,
		[]string{"emails"},
	},
	{
		"SR-17 value path with a sub-attribute, add", `[{"op":"Add","path":"emails[type eq \"home\"].primary","value":"True"}]`,
		`{"emails":[{"value":"alice@example.com","type":"work","primary":true},{"value":"a@home.example","type":"home","primary":true}]}`,
		[]string{"emails"},
	},
	{
		"SR-17 value path that matches none, add creates the element", `[{"op":"add","path":"emails[type eq \"other\"].value","value":"o@example.com"}]`,
		`{"emails":[{"value":"alice@example.com","type":"work","primary":true},{"value":"a@home.example","type":"home"},{"type":"other","value":"o@example.com"}]}`,
		[]string{"emails"},
	},
	{
		"SR-17 value path that matches none, replace creates the element",
		`[{"op":"replace","path":"emails[type eq \"other\" and primary eq false].value","value":"o@example.com"}]`,
		`{"emails":[{"value":"alice@example.com","type":"work","primary":true},{"value":"a@home.example","type":"home"},{"type":"other","primary":false,"value":"o@example.com"}]}`,
		[]string{"emails"},
	},
	{
		"SR-17 value path on an attribute without a value", `[{"op":"remove","path":"emails"},{"op":"Replace","path":"emails[type eq \"work\"].value","value":"w@example.com"}]`,
		`{"emails":[{"type":"work","value":"w@example.com"}]}`,
		[]string{"emails"},
	},
	{
		"SR-17 value path without a sub-attribute merges an object",
		`[{"op":"replace","path":"emails[type eq \"home\"]","value":{"value":"h@example.com","primary":"false","display":null}}]`,
		`{"emails":[{"value":"alice@example.com","type":"work","primary":true},{"value":"h@example.com","type":"home","primary":false}]}`,
		[]string{"emails"},
	},
	{
		"SR-17 remove with a value path", `[{"op":"remove","path":"members[value eq \"BOB\"]"}]`,
		`{"members":[{"value":"carol","display":"carol"}]}`,
		[]string{"members"},
	},
	{
		"SR-19 remove with a value path that matches none", `[{"op":"remove","path":"members[value eq \"dave\"]"}]`,
		`{}`,
		[]string{"members"},
	},
	{
		"SR-17 remove with a value path of two members", `[{"op":"remove","path":"members[value eq \"bob\" or value eq \"carol\"]"}]`,
		`{"members":null}`,
		[]string{"members"},
	},
	{
		"SR-17 remove of members with the members in value", `[{"op":"Remove","path":"members","value":[{"value":"Carol"},{"$ref":null,"value":"dave"}]}]`,
		`{"members":[{"value":"bob","display":"bob"}]}`,
		[]string{"members"},
	},
	{
		"SR-17 remove of members with bare values", `[{"op":"remove","path":"members","value":["bob"]}]`,
		`{"members":[{"value":"carol","display":"carol"}]}`,
		[]string{"members"},
	},
	{
		"SR-17 pathless remove with the members in value", `[{"op":"remove","value":{"members":[{"value":"bob"}]}}]`,
		`{"members":[{"value":"carol","display":"carol"}]}`,
		[]string{"members"},
	},
	{
		"SR-17 remove of a whole attribute", `[{"op":"remove","path":"members"},{"op":"remove","path":"displayName"},{"op":"remove","path":"name"}]`,
		`{"members":null,"displayName":null,"name":null}`,
		[]string{"members", "displayName", "name"},
	},
	{
		"RFC 7644 3.5.2.2 remove of a sub-attribute", `[{"op":"remove","path":"emails[type eq \"work\"].primary"},{"op":"remove","path":"name.givenName"}]`,
		`{"emails":[{"value":"alice@example.com","type":"work"},{"value":"a@home.example","type":"home"}],"name":null}`,
		[]string{"emails", "name"},
	},
	{
		"RFC 7644 3.5.2.2 remove of a sub-attribute of every element", `[{"op":"remove","path":"emails.type"}]`,
		`{"emails":[{"value":"alice@example.com","primary":true},{"value":"a@home.example"}]}`,
		[]string{"emails"},
	},
	{
		"SR-17 add to members, one already present",
		`[{"op":"add","path":"members","value":[{"value":"BOB","display":"Bob"},{"$ref":null,"value":"dave"},{"value":"dave"}]}]`,
		`{"members":[{"value":"bob","display":"bob"},{"value":"carol","display":"carol"},{"value":"dave"}]}`,
		[]string{"members"},
	},
	{
		"SR-17 add of one member as an object", `[{"op":"add","path":"members","value":{"value":"dave"}}]`,
		`{"members":[{"value":"bob","display":"bob"},{"value":"carol","display":"carol"},{"value":"dave"}]}`,
		[]string{"members"},
	},
	{
		"SR-17 pathless add of members", `[{"op":"add","value":{"members":[{"value":"dave","display":"Dave"}]}}]`,
		`{"members":[{"value":"bob","display":"bob"},{"value":"carol","display":"carol"},{"value":"dave"}]}`,
		[]string{"members"},
	},
	{
		"SR-17 replace of members with a list", `[{"op":"replace","path":"members","value":[{"value":"dave","display":"Dave"},{"value":"erin"}]}]`,
		`{"members":[{"value":"dave"},{"value":"erin"}]}`,
		[]string{"members"},
	},
	{
		"SR-17 replace of members with an empty list", `[{"op":"replace","path":"members","value":[]}]`,
		`{"members":null}`,
		[]string{"members"},
	},
	{
		"SR-10 replace of emails with a list", `[{"op":"replace","path":"emails","value":[{"value":"n@example.com","type":"work","primary":"TRUE"}]}]`,
		`{"emails":[{"value":"n@example.com","type":"work","primary":true}]}`,
		[]string{"emails"},
	},
	{
		"SR-17 booleans as strings", `[{"op":"replace","path":"active","value":"False"},{"op":"add","value":{"active":"TRUE"}},{"op":"Replace","path":"active","value":"false"}]`,
		`{"active":false}`,
		[]string{"active"},
	},
	{
		"add to a simple multi-valued attribute, compared exactly", `[{"op":"add","path":"tags","value":["Blue","blue"]},{"op":"add","path":"tags","value":"red"}]`,
		`{"tags":["Blue","blue","red"]}`,
		[]string{"tags"},
	},
	{
		"add of a sub-attribute to every element", `[{"op":"add","path":"emails.primary","value":false}]`,
		`{"emails":[{"value":"alice@example.com","type":"work","primary":false},{"value":"a@home.example","type":"home","primary":false}]}`,
		[]string{"emails"},
	},
	{
		"replace of a single complex attribute", `[{"op":"replace","path":"name","value":{"GIVENNAME":"Al","honorific":"Dr"}}]`,
		`{"name":{"givenName":"Al","honorific":"Dr"}}`,
		[]string{"name"},
	},
	{
		"an integer", `[{"op":"replace","path":"level","value":9}]`, `{"level":9}`, []string{"level"},
	},
	{
		"ignored: a replace whose path is an ignored attribute", `[{"op":"replace","path":"nickName","value":"Al"}]`, `{}`, nil,
	},
	{
		"ignored: a sub-attribute of an ignored attribute", `[{"op":"Add","path":"NICKNAME.short","value":{"x":1}}]`, `{}`, nil,
	},
	{
		"ignored: a replace whose path carries an ignored schema URN", `[{"op":"replace","path":"` + ignoredSchema + `:employeeNumber","value":"7"}]`,
		`{}`, nil,
	},
	{
		"ignored: a remove under an ignored schema URN", `[{"op":"remove","path":"` + ignoredSchema + `:manager"}]`, `{}`, nil,
	},
	{
		"ignored: a pathless replace with an ignored URN key beside a defined attribute",
		`[{"op":"replace","value":{"` + ignoredSchema + `":{"employeeNumber":"7"},"` + ignoredSchema + `:department":"x","nickName":"Al","active":false}}]`,
		`{"active":false}`,
		[]string{"active"},
	},
	{
		"a value path on a number without a type creates the element", `[{"op":"add","path":"emails[rank eq 3].value","value":"r@example.com"}]`,
		`{"emails":[{"value":"alice@example.com","type":"work","primary":true},{"value":"a@home.example","type":"home"},{"rank":3,"value":"r@example.com"}]}`,
		[]string{"emails"},
	},
	{
		"a sub-attribute of an attribute without a value creates one element", `[{"op":"remove","path":"emails"},{"op":"add","path":"emails.primary","value":true}]`,
		`{"emails":[{"primary":true}]}`,
		[]string{"emails"},
	},
	{"no operations", `[]`, `{}`, nil},
}

// TestUnitSCIMPatchApply: each PATCH form research 45 SR-10 and SR-17 mark
// accepted produces the expected resource, and an operation on an ignored
// attribute or under an ignored schema URN succeeds and changes nothing.
func TestUnitSCIMPatchApply(t *testing.T) {
	for _, c := range patchCases {
		t.Run(c.name, func(t *testing.T) {
			p, err := scim.ParsePatch(operations(t, c.ops), fixture)
			if err != nil {
				t.Fatalf("ParsePatch: %v", err)
			}
			in := decode(t, patchBase)
			got, err := p.Apply(in)
			if err != nil {
				t.Fatalf("Apply: %v", err)
			}
			if want := with(t, c.want); !reflect.DeepEqual(got, want) {
				g, _ := json.Marshal(got)
				w, _ := json.Marshal(want)
				t.Errorf("got  %s\nwant %s", g, w)
			}
			if !reflect.DeepEqual(in, decode(t, patchBase)) {
				t.Error("Apply changed its input")
			}
			for _, def := range fixture.Attributes {
				want := false
				for _, name := range c.touches {
					want = want || name == def.Name
				}
				if p.Touches(def.Name) != want || p.Touches(strings.ToUpper(def.Name)) != want {
					t.Errorf("Touches(%s) = %v, want %v", def.Name, !want, want)
				}
			}
			if p.Touches("nickName") || p.Touches(ignoredSchema) {
				t.Error("the patch touches an ignored name")
			}
		})
	}
	t.Run("a stored key in another case is rewritten under its name", func(t *testing.T) {
		p, err := scim.ParsePatch(operations(t, `[{"op":"replace","path":"active","value":false},{"op":"add","path":"name.givenName","value":"Al"}]`), fixture)
		if err != nil {
			t.Fatal(err)
		}
		got, err := p.Apply(scim.Resource{"ACTIVE": true, "Name": map[string]any{"GivenName": "Alice"}})
		want := scim.Resource{"active": false, "name": map[string]any{"givenName": "Al"}}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("got %v, %v; want %v", got, err, want)
		}
	})
	t.Run("a nil resource", func(t *testing.T) {
		p, err := scim.ParsePatch(operations(t, `[{"op":"add","path":"active","value":true},{"op":"remove","path":"members[value eq \"x\"]"}]`), fixture)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := p.Apply(nil); err != nil || !reflect.DeepEqual(got, scim.Resource{"active": true}) {
			t.Errorf("got %v, %v", got, err)
		}
	})
	t.Run("the patch is not changed by applying it", func(t *testing.T) {
		p, err := scim.ParsePatch(operations(t, `[{"op":"add","path":"members","value":[{"value":"dave"}]}]`), fixture)
		if err != nil {
			t.Fatal(err)
		}
		first, _ := p.Apply(scim.Resource{})
		first["members"].([]any)[0].(map[string]any)["value"] = "mallory" //nolint:forcetypeassert // the shape Apply just built
		second, _ := p.Apply(scim.Resource{})
		if want := decode(t, `{"members":[{"value":"dave"}]}`); !reflect.DeepEqual(second, want) {
			t.Errorf("a second Apply gave %v", second)
		}
	})
}

// members is a JSON list of n distinct member elements.
func members(n int) string {
	var b strings.Builder
	b.WriteByte('[')
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"value":"u%d"}`, i)
	}
	b.WriteByte(']')
	return b.String()
}

// patchRefusals are the refused forms with the status and scimType research
// 45 records for each. The fuzz target seeds from them.
var patchRefusals = []struct {
	name, ops string
	status    int
	scimType  string
}{
	{"an op that is not add, remove or replace", `[{"op":"move","path":"active","value":true}]`, 400, scim.TypeInvalidSyntax},
	{"no op", `[{"path":"active","value":true}]`, 400, scim.TypeInvalidSyntax},
	{"a long op", `[{"op":"` + strings.Repeat("é", 100) + `","path":"active"}]`, 400, scim.TypeInvalidSyntax},
	{"a path the parser rejects", `[{"op":"replace","path":"emails[type eq","value":"x"}]`, 400, scim.TypeInvalidPath},
	{"a path with two sub-attributes", `[{"op":"replace","path":"name.givenName.x","value":"x"}]`, 400, scim.TypeInvalidPath},
	{"a path that is a filter", `[{"op":"replace","path":"active eq true","value":"x"}]`, 400, scim.TypeInvalidPath},
	{"a path naming an attribute neither defined nor ignored", `[{"op":"replace","path":"shoeSize","value":9}]`, 400, scim.TypeInvalidPath},
	{"a pathless key neither defined nor ignored", `[{"op":"replace","value":{"active":false,"shoeSize":9}}]`, 400, scim.TypeInvalidPath},
	{"a schema URN neither the resource's nor ignored", `[{"op":"replace","path":"urn:example:other:2.0:Thing:active","value":false}]`, 400, scim.TypeInvalidPath},
	{"a sub-attribute of a simple attribute", `[{"op":"replace","path":"userName.first","value":"x"}]`, 400, scim.TypeInvalidPath},
	{"a value path on a simple attribute", `[{"op":"remove","path":"userName[value eq \"x\"]"}]`, 400, scim.TypeInvalidPath},
	{"a value path on a single complex attribute", `[{"op":"remove","path":"name[givenName eq \"x\"]"}]`, 400, scim.TypeInvalidPath},
	{"a value filter with a wrong-typed value", `[{"op":"remove","path":"members[value eq 7]"}]`, 400, scim.TypeInvalidPath},
	{
		"one byte over the path length bound",
		`[{"op":"remove","path":"members[value eq \"` + strings.Repeat("a", scim.MaxFilterLength+1-len(`members[value eq ""]`)) + `\"]"}]`,
		400,
		scim.TypeInvalidPath,
	},
	{"a path over the nesting bound", `[{"op":"remove","path":"members[` + nested(scim.MaxFilterNesting) + `]"}]`, 400, scim.TypeInvalidPath},
	{"a remove without a path and without a value", `[{"op":"remove"}]`, 400, scim.TypeNoTarget},
	{"a remove with a blank path", `[{"op":"Remove","path":"  "}]`, 400, scim.TypeNoTarget},
	{"a pathless remove whose value is not an object", `[{"op":"remove","value":[{"value":"bob"}]}]`, 400, scim.TypeNoTarget},
	{"a pathless remove of a simple attribute", `[{"op":"remove","value":{"active":true}}]`, 400, scim.TypeNoTarget},
	{"a pathless remove whose key lists nothing", `[{"op":"remove","value":{"members":null}}]`, 400, scim.TypeNoTarget},
	{"a read-only target", `[{"op":"add","path":"groups","value":[{"value":"Admins"}]}]`, 400, scim.TypeMutability},
	{"a read-only target in a pathless object", `[{"op":"replace","value":{"groups":[]}}]`, 400, scim.TypeMutability},
	{"a remove of a read-only target", `[{"op":"remove","path":"groups[value eq \"Readers\"]"}]`, 400, scim.TypeMutability},
	{"a read-only sub-attribute", `[{"op":"replace","path":"members[value eq \"bob\"].display","value":"Bob"}]`, 400, scim.TypeMutability},
	{"a string that is not a boolean", `[{"op":"replace","path":"active","value":"yes"}]`, 400, scim.TypeInvalidValue},
	{"a number for a boolean", `[{"op":"replace","path":"active","value":1}]`, 400, scim.TypeInvalidValue},
	{"a number for a string", `[{"op":"replace","path":"displayName","value":7}]`, 400, scim.TypeInvalidValue},
	{"null for a string", `[{"op":"replace","path":"displayName","value":null}]`, 400, scim.TypeInvalidValue},
	{"a string for an integer", `[{"op":"replace","path":"level","value":"3"}]`, 400, scim.TypeInvalidValue},
	{"a fraction for an integer", `[{"op":"replace","path":"level","value":3.5}]`, 400, scim.TypeInvalidValue},
	{"a string for a complex attribute", `[{"op":"replace","path":"name","value":"Alice"}]`, 400, scim.TypeInvalidValue},
	{"a string for an element", `[{"op":"add","path":"members","value":["bob"]}]`, 400, scim.TypeInvalidValue},
	{"a wrong-typed sub-attribute in an element", `[{"op":"add","path":"members","value":[{"value":7}]}]`, 400, scim.TypeInvalidValue},
	{"a wrong-typed listed removal", `[{"op":"remove","path":"members","value":[{"value":7}]}]`, 400, scim.TypeInvalidValue},
	{"an object for a simple multi-valued attribute", `[{"op":"add","path":"tags","value":[{"value":"x"}]}]`, 400, scim.TypeInvalidValue},
	{"an object for a sub-attribute", `[{"op":"replace","path":"emails[type eq \"work\"].value","value":{"x":1}}]`, 400, scim.TypeInvalidValue},
	{"a list for a sub-attribute without a type", `[{"op":"replace","path":"emails[primary eq true].type","value":["work"]}]`, 400, scim.TypeInvalidValue},
	{"a string for a value path's element", `[{"op":"replace","path":"emails[type eq \"work\"]","value":"x"}]`, 400, scim.TypeInvalidValue},
	{"a pathless add whose value is not an object", `[{"op":"add","value":"active"}]`, 400, scim.TypeInvalidValue},
	{"a pathless replace without a value", `[{"op":"replace"}]`, 400, scim.TypeInvalidValue},
	{"one member over the bound in one request", `[{"op":"replace","path":"members","value":` + members(scim.MaxMembers+1) + `}]`, 413, ""},
}

// TestUnitSCIMPatchRefusals: each refused form has its recorded status and
// scimType, at ParsePatch or at Apply, and the operation and member bounds
// of research 45 SR-20 are accepted exactly and refused one over.
func TestUnitSCIMPatchRefusals(t *testing.T) {
	for _, c := range patchRefusals {
		t.Run(c.name, func(t *testing.T) {
			_, err := scim.ParsePatch(operations(t, c.ops), fixture)
			refused(t, err, c.status, c.scimType)
		})
	}
	apply := func(t *testing.T, ops string, r scim.Resource) (scim.Resource, error) {
		t.Helper()
		p, err := scim.ParsePatch(operations(t, ops), fixture)
		if err != nil {
			t.Fatalf("ParsePatch: %v", err)
		}
		return p.Apply(r)
	}
	t.Run("a filter that describes no element and matches none", func(t *testing.T) {
		for _, ops := range []string{
			`[{"op":"replace","path":"emails[type ne \"work\" and type ne \"home\"].value","value":"x@example.com"}]`,
			`[{"op":"add","path":"emails[type eq \"x\" or type eq \"y\"].value","value":"x@example.com"}]`,
			`[{"op":"add","path":"emails[not (type pr)].value","value":"x@example.com"}]`,
			`[{"op":"add","path":"emails[type eq \"x\" and value pr].value","value":"x@example.com"}]`,
		} {
			_, err := apply(t, ops, decode(t, patchBase))
			refused(t, err, http.StatusBadRequest, scim.TypeNoTarget)
		}
	})
	t.Run("the operation bound", func(t *testing.T) {
		one := scim.Operation{Op: "replace", Path: "active", Value: true}
		at := make([]scim.Operation, scim.MaxPatchOperations)
		for i := range at {
			at[i] = one
		}
		if _, err := scim.ParsePatch(at, fixture); err != nil {
			t.Errorf("%d operations: %v", len(at), err)
		}
		_, err := scim.ParsePatch(append(at, one), fixture)
		refused(t, err, http.StatusRequestEntityTooLarge, "")
	})
	t.Run("the member bound", func(t *testing.T) {
		full := `[{"op":"replace","path":"members","value":` + members(scim.MaxMembers) + `}]`
		got, err := apply(t, full, scim.Resource{})
		if list, _ := got["members"].([]any); err != nil || len(list) != scim.MaxMembers {
			t.Fatalf("%d members in one request: %d stored, %v", scim.MaxMembers, len(list), err)
		}
		// A member already there does not count twice, so the full list
		// still takes it; one more name does not fit.
		if _, err := apply(t, `[{"op":"add","path":"members","value":[{"value":"U0"}]}]`, got); err != nil {
			t.Errorf("adding a present member to a full list: %v", err)
		}
		before := len(got["members"].([]any)) //nolint:forcetypeassert // checked above
		for _, ops := range []string{
			`[{"op":"add","path":"members","value":[{"value":"extra"}]}]`,
			`[{"op":"add","path":"members[value eq \"extra\"].display2","value":"x"}]`,
			`[{"op":"replace","path":"members[value eq \"extra\"]","value":{"value":"extra"}}]`,
		} {
			_, err := apply(t, ops, got)
			refused(t, err, http.StatusRequestEntityTooLarge, "")
		}
		if len(got["members"].([]any)) != before { //nolint:forcetypeassert // checked above
			t.Error("a refused add grew the input")
		}
	})
	t.Run("the path bounds, accepted exactly", func(t *testing.T) {
		long := `members[value eq "` + strings.Repeat("a", scim.MaxFilterLength-len(`members[value eq ""]`)) + `"]`
		// The parser's path grammar nests a value filter two levels at most,
		// so the nesting bound is only ever met by brackets; the deepest
		// form it reads is accepted.
		deep := `members[not (value eq "a" and display pr)]`
		for _, path := range []string{long, deep} {
			if _, err := scim.ParsePatch([]scim.Operation{{Op: "remove", Path: path}}, fixture); err != nil {
				t.Errorf("a path at its bound (%d bytes): %v", len(path), err)
			}
		}
	})
	t.Run("the detail repeats at most 64 bytes, cut on a rune", func(t *testing.T) {
		_, err := scim.ParsePatch([]scim.Operation{{Op: strings.Repeat("é", 100)}}, fixture)
		if strings.Contains(err.Error(), strings.Repeat("é", 33)) || !strings.Contains(err.Error(), strings.Repeat("é", 32)) {
			t.Errorf("detail: %v", err)
		}
		_, err = scim.ParsePatch([]scim.Operation{{Op: strings.Repeat("a", 63) + "é" + "tail"}}, fixture)
		if strings.Contains(err.Error(), "tail") || !strings.Contains(err.Error(), strings.Repeat("a", 63)+`"`) {
			t.Errorf("a rune across the limit: %v", err)
		}
	})
}

// TestUnitSCIMPatchLeavesInputUntouched: wherever in a request the refused
// operation is, the caller's resource is what it was, nested lists and maps
// included, and no result is returned.
func TestUnitSCIMPatchLeavesInputUntouched(t *testing.T) {
	good := []string{
		`{"op":"add","path":"members","value":[{"value":"dave"}]}`,
		`{"op":"replace","path":"emails[type eq \"work\"].value","value":"changed@example.com"}`,
		`{"op":"remove","path":"name.givenName"}`,
	}
	// Refused when applied, not when parsed: the filter matches no element
	// and describes none.
	const bad = `{"op":"replace","path":"emails[type ne \"work\" and type ne \"home\"].value","value":"x@example.com"}`
	// Refused when parsed.
	const malformed = `{"op":"replace","path":"shoeSize","value":9}`
	for position := range 3 {
		for name, refusal := range map[string]string{"at Apply": bad, "at ParsePatch": malformed} {
			t.Run(fmt.Sprintf("operation %d refused %s", position+1, name), func(t *testing.T) {
				ops := append([]string(nil), good...)
				ops[position] = refusal
				in := decode(t, patchBase)
				p, err := scim.ParsePatch(operations(t, "["+strings.Join(ops, ",")+"]"), fixture)
				var out scim.Resource
				if err == nil {
					out, err = p.Apply(in)
				}
				if err == nil || out != nil {
					t.Fatalf("the request was applied: %v, %v", out, err)
				}
				if !reflect.DeepEqual(in, decode(t, patchBase)) {
					t.Errorf("the input changed: %v", in)
				}
			})
		}
	}
}
