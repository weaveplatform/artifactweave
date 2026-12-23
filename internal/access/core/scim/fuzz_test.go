package scim_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/scim"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// documented asserts err is a refusal of a documented class: a 400 with one
// of the allowed scimTypes or, where over is set, a 413 without one.
func documented(t *testing.T, err error, over bool, scimTypes ...string) {
	t.Helper()
	var ae *apierror.Error
	if !errors.As(err, &ae) {
		t.Fatalf("error %v is not an *apierror.Error", err)
	}
	if over && ae.Status == http.StatusRequestEntityTooLarge && !slices.Contains(scimTypes, ae.Code) {
		return
	}
	if ae.Status != http.StatusBadRequest || !slices.Contains(scimTypes, ae.Code) {
		t.Fatalf("refused with %d %q (%s), want 400 and one of %v", ae.Status, ae.Code, ae.Message, scimTypes)
	}
}

// FuzzSCIMFilter: ParseFilter returns without panicking, accepts nothing
// over the length bound, refuses only with 400 invalidFilter, and an
// accepted filter's Match returns on every fixture resource.
func FuzzSCIMFilter(f *testing.F) {
	for _, c := range filterCases {
		f.Add(c.filter)
	}
	for _, c := range filterRefusals {
		f.Add(c.filter)
	}
	for _, src := range []string{
		`((((`, `))))`, `emails[[[[`, `emails[value eq "a"]]`, `emails[value eq "a")`, `(userName eq "a"]`,
		`userName eq "`, `userName eq "a\`, `userName eq "a\"`, `"`, `""`,
		strings.Repeat("not (", 10000), nested(10000), strings.Repeat("(", 10000),
		"userName eq \"\xff\xfe\"", "\xc3\x28 pr", "userName\x00 pr", "\x00", "userName eq \"a\x00\"",
		`userName eq "\u00e9"`, `userName eq 1e309`, `level eq -0`, `level eq 1e3`, `level gt 9223372036854775808`,
		`a.b.c pr`, `urn:pr`, `urn:: pr`, `:userName pr`, `emails[].value pr`, `emails[value pr].value pr`,
		`userName eq "a" and`, `and`, `not`, `not not (active pr)`, `pr`, `eq eq eq`, `active eq TRUE`,
	} {
		f.Add(src)
	}
	resources := fixtures(f)
	f.Fuzz(func(t *testing.T, src string) {
		flt, err := scim.ParseFilter(src, fixture)
		if err != nil {
			documented(t, err, false, scim.TypeInvalidFilter)
			return
		}
		if len(src) > scim.MaxFilterLength {
			t.Fatalf("a filter of %d bytes was accepted", len(src))
		}
		for _, r := range resources {
			flt.Match(r)
		}
		flt.Match(nil)
		flt.Equality("userName")
	})
}

// FuzzSCIMPatch: ParsePatch and Apply return without panicking, the input
// resource is what it was afterwards, an accepted result holds no
// multi-valued attribute over the member bound, and a refusal has a
// documented class.
func FuzzSCIMPatch(f *testing.F) {
	seed := func(ops string) {
		for _, o := range operations(f, ops) {
			value, err := json.Marshal(o.Value)
			if err != nil {
				f.Fatal(err)
			}
			f.Add(o.Op, o.Path, string(value))
		}
	}
	for _, c := range patchCases {
		seed(c.ops)
	}
	for _, c := range patchRefusals {
		if len(c.ops) < 1<<16 {
			seed(c.ops)
		}
	}
	for _, c := range [][3]string{
		{"add", `emails[`, `"x"`},
		{"add", `emails[type eq "work"`, `"x"`},
		{"add", `emails[type eq "work]`, `"x"`},
		{"remove", `members[value eq "a"]]`, `null`},
		{"replace", "na\x00me", `"x"`},
		{"replace", "\xff\xfe", `"x"`},
		{"\xff", "active", `true`},
		{"add", strings.Repeat("(", 5000), `1`},
		{"add", "members[" + nested(10000) + "]", `1`},
		{"add", "members", `[[[[[[]]]]]]`},
		{"add", "members", `[{"value":{"value":"x"}}]`},
		{"replace", "", `{"":1}`},
		{"replace", "", `{"members[value eq \"a\"].value":"b","members":[],"emails.value":"x"}`},
		{"add", "emails[type eq \"a\" and primary eq true].value", `"x"`},
		{"add", "name", `{"":null,"givenName":""}`},
		{"remove", "emails.value", `null`},
		{"add", "tags", `[1,true,"a",null]`},
		{"replace", "level", `1e300`},
		{"add", "active", `not json`},
	} {
		f.Add(c[0], c[1], c[2])
	}
	f.Fuzz(func(t *testing.T, op, path, value string) {
		var v any
		if json.Unmarshal([]byte(value), &v) != nil {
			// Not JSON: the text itself is a value a client could send.
			v = value
		}
		// Twice, so the second operation meets what the first left.
		ops := []scim.Operation{{Op: op, Path: path, Value: v}, {Op: op, Path: path, Value: v}}
		all := []string{
			scim.TypeInvalidPath, scim.TypeNoTarget, scim.TypeInvalidValue, scim.TypeInvalidSyntax, scim.TypeMutability,
		}
		p, err := scim.ParsePatch(ops, fixture)
		if err != nil {
			documented(t, err, true, all...)
			return
		}
		in, keep := decode(t, patchBase), decode(t, patchBase)
		out, err := p.Apply(in)
		if !reflect.DeepEqual(in, keep) {
			t.Fatalf("Apply changed its input: %v", in)
		}
		if err != nil {
			documented(t, err, true, all...)
			return
		}
		for name, attr := range out {
			if list, ok := attr.([]any); ok && len(list) > scim.MaxMembers {
				t.Fatalf("%s holds %d elements", name, len(list))
			}
		}
		if _, err := json.Marshal(out); err != nil {
			t.Fatalf("the result is not JSON: %v", err)
		}
		for _, def := range fixture.Attributes {
			p.Touches(def.Name)
		}
	})
}
