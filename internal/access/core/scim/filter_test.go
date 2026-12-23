package scim_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/scim"
)

// filterCases are the accepted filters, each with the fixtures it matches.
// The fuzz target seeds from them.
var filterCases = []struct {
	name, filter string
	want         []string
}{
	{"userName eq (SR-17 lookup)", `userName eq "alice"`, []string{"alice"}},
	{"attribute and value in another case (RFC 7643 2.1)", `USERNAME EQ "ALICE"`, []string{"alice"}},
	{"a stored name in another case", `userName eq "bob"`, []string{"bob"}},
	{"a stored key in another case", `userName eq "carol"`, []string{"carol"}},
	{"displayName eq with exact case (SR-17 lookup)", `displayName eq "Alice A"`, []string{"alice"}},
	{"displayName eq does not fold", `displayName eq "alice a"`, []string{"bob"}},
	{"emails.value eq", `emails.value eq "ALICE@example.com"`, []string{"alice"}},
	{"emails[value eq]", `emails[value eq "bob@example.com"]`, []string{"bob"}},
	{"a value path joins its conditions on one element", `emails[type eq "home" and primary eq true]`, nil},
	{"a value path on a sub-attribute without a type", `emails[type eq "WORK" and primary eq true]`, []string{"alice"}},
	{"a sub-attribute without a type", `emails.type eq "home"`, []string{"alice"}},
	{"not inside a value path", `emails[not (type pr)]`, []string{"bob"}},
	{"active eq true", `active eq true`, []string{"alice", "carol"}},
	{"active eq false", `active eq false`, []string{"bob"}},
	{"active ne true", `active ne true`, []string{"bob"}},
	{"ne holds without the attribute", `displayName ne "Alice A"`, []string{"bob", "carol"}},
	{"ne on a list holds when no element is equal", `emails.value ne "alice@example.com"`, []string{"bob", "carol"}},
	{"pr", `displayName pr`, []string{"alice", "bob"}},
	{"pr on a boolean", `active pr`, []string{"alice", "bob", "carol"}},
	{"pr on an empty list", `emails pr`, []string{"alice", "bob"}},
	{"pr on a complex attribute", `name pr`, []string{"alice"}},
	{"pr on a list holding a null", `tags pr`, []string{"alice", "bob"}},
	{"pr on a sub-attribute", `name.givenName pr`, []string{"alice"}},
	{"co", `userName co "LIC"`, []string{"alice"}},
	{"sw", `userName sw "b"`, []string{"bob"}},
	{"ew", `emails.value ew "@EXAMPLE.COM"`, []string{"alice", "bob"}},
	{"gt on a string", `userName gt "alice"`, []string{"bob", "carol"}},
	{"ge on a string", `userName ge "bob"`, []string{"bob", "carol"}},
	{"lt on a string", `userName lt "bob"`, []string{"alice"}},
	{"le on a dateTime", `created le "2026-01-02T03:04:05Z"`, []string{"alice"}},
	{"eq on an integer", `level eq 3`, []string{"alice"}},
	{"gt on an integer", `level gt 3`, []string{"bob"}},
	{"le on an integer with a fraction", `level le 3.5`, []string{"alice"}},
	{"ne on an integer", `level ne 7`, []string{"alice", "carol"}},
	{"and", `active eq true and userName sw "a"`, []string{"alice"}},
	{"or", `userName eq "alice" or userName eq "bob"`, []string{"alice", "bob"}},
	{"not", `not (active eq true)`, []string{"bob"}},
	{"and binds before or", `userName eq "carol" or active eq true and level eq 3`, []string{"alice", "carol"}},
	{"parentheses", `(userName eq "carol" or active eq false) and emails pr`, []string{"bob"}},
	{"the resource's own schema URN", fixtureSchema + `:userName eq "alice"`, []string{"alice"}},
	{"the schema URN in another case", strings.ToUpper(fixtureSchema) + `:userName eq "alice"`, []string{"alice"}},
	{"the schema URN on a value path", fixtureSchema + `:emails[value co "home"]`, []string{"alice"}},
	{"a simple multi-valued attribute, compared exactly", `tags eq "Blue"`, []string{"alice"}},
	{"a simple multi-valued attribute in another case", `tags eq "blue"`, nil},
	{"an escaped quote in the value", `userName eq "a\"b"`, nil},
	{"an ignored attribute with eq", `nickName eq "alice"`, nil},
	{"an ignored attribute with pr", `nickName pr`, nil},
	{"an ignored attribute with a sub-attribute", `NICKNAME.x co "a"`, nil},
	{"an ignored attribute with a value path", `nickName[x eq 1]`, nil},
	{"an attribute under an ignored schema URN with eq", ignoredSchema + `:employeeNumber eq "7"`, nil},
	{"an attribute under an ignored schema URN with pr", ignoredSchema + `:manager.value pr`, nil},
	{"an ignored schema URN alone", ignoredSchema + ` pr`, nil},
	{"an ignored comparison beside a defined one", `nickName pr or userName eq "bob"`, []string{"bob"}},
	{"the empty filter", ``, []string{"alice", "bob", "carol"}},
	{"a blank filter", "  \t", []string{"alice", "bob", "carol"}},
	{"space around the filter", ` userName eq "alice" `, []string{"alice"}},
}

// TestUnitSCIMFilterMatch: each accepted form of research 45 SR-13 and SR-17
// matches exactly the fixtures it should. Attribute names never regard case;
// string values fold unless the definition compares exactly.
func TestUnitSCIMFilterMatch(t *testing.T) {
	for _, c := range filterCases {
		t.Run(c.name, func(t *testing.T) {
			f, err := scim.ParseFilter(c.filter, fixture)
			if err != nil {
				t.Fatalf("ParseFilter(%s): %v", c.filter, err)
			}
			var got []string
			for name, r := range fixtures(t) {
				if f.Match(r) {
					got = append(got, name)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, c.want) {
				t.Errorf("%s matches %v, want %v", c.filter, got, c.want)
			}
		})
	}
	t.Run("the zero Filter", func(t *testing.T) {
		if !(scim.Filter{}).Match(scim.Resource{}) || !(scim.Filter{}).Match(nil) {
			t.Error("the zero Filter does not match everything")
		}
	})
	t.Run("values that are not what the definition says", func(t *testing.T) {
		// A resource the caller built wrongly matches nothing instead of
		// panicking.
		odd := scim.Resource{"userName": 7.0, "active": "yes", "level": "3", "emails": "x", "name": []any{1.0}}
		for _, src := range []string{
			`userName eq "7"`, `active eq true`, `level eq 3`, `emails.value eq "x"`, `emails[value eq "x"]`,
			`name.givenName pr`,
		} {
			f, err := scim.ParseFilter(src, fixture)
			if err != nil {
				t.Fatal(err)
			}
			if f.Match(odd) {
				t.Errorf("%s matches a wrongly typed resource", src)
			}
		}
	})
}

// TestUnitSCIMFilterEquality: Equality reports the one lookup every client
// sends, with the value as the client wrote it, and nothing for any other
// filter.
func TestUnitSCIMFilterEquality(t *testing.T) {
	for _, c := range []struct {
		filter, attr, want string
		ok                 bool
	}{
		{`userName eq "Alice"`, "userName", "Alice", true},
		{`USERNAME EQ "Alice"`, "username", "Alice", true},
		{fixtureSchema + `:userName eq "a\"b"`, "userName", `a"b`, true},
		{`displayName eq "Team A"`, "displayName", "Team A", true},
		{`userName eq "alice"`, "displayName", "", false},
		{`userName ne "alice"`, "userName", "", false},
		{`userName sw "alice"`, "userName", "", false},
		{`userName eq "alice" and active eq true`, "userName", "", false},
		{`not (userName eq "alice")`, "userName", "", false},
		{`emails.value eq "a@b"`, "emails", "", false},
		{`emails[value eq "a@b"]`, "emails", "", false},
		{`emails.type eq "work"`, "emails", "", false},
		{`active eq true`, "active", "", false},
		{`level eq 3`, "level", "", false},
		{`nickName eq "x"`, "nickName", "", false},
		{``, "userName", "", false},
		{`userName eq "alice"`, "", "", false},
	} {
		f, err := scim.ParseFilter(c.filter, fixture)
		if err != nil {
			t.Fatalf("ParseFilter(%s): %v", c.filter, err)
		}
		if got, ok := f.Equality(c.attr); got != c.want || ok != c.ok {
			t.Errorf("(%s).Equality(%s) = %q, %v; want %q, %v", c.filter, c.attr, got, ok, c.want, c.ok)
		}
	}
}

// nested is `not (` n times around one comparison: n levels of nesting.
func nested(n int) string {
	return strings.Repeat("not (", n) + "active pr" + strings.Repeat(")", n)
}

// filterRefusals are filters refused with 400 invalidFilter. The fuzz
// target seeds from them.
var filterRefusals = []struct{ name, filter string }{
	{"an unknown attribute", `shoeSize eq "9"`},
	{"an unknown attribute beside a defined one", `userName pr and shoeSize pr`},
	{"an unknown schema URN", `urn:example:other:2.0:Thing:userName eq "a"`},
	{"an unknown schema URN on a value path", `urn:example:other:2.0:Thing:emails[value pr]`},
	{"a sub-attribute of a simple attribute", `userName.first eq "a"`},
	{"a value path on a simple attribute", `userName[value eq "a"]`},
	{"gt on a boolean", `active gt true`},
	{"ge on a boolean", `active ge false`},
	{"lt on a boolean", `active lt true`},
	{"le on a boolean", `active le true`},
	{"co on a boolean", `active co true`},
	{"sw on a boolean", `active sw true`},
	{"ew on a boolean", `active ew true`},
	{"co on an integer", `level co 3`},
	{"pr with a value", `userName pr "alice"`},
	{"a string for a boolean", `active eq "true"`},
	{"a boolean for a string", `userName eq true`},
	{"a number for a string", `userName eq 7`},
	{"a string for an integer", `level eq "3"`},
	{"null for a string", `userName eq null`},
	{"null for a sub-attribute without a type", `emails.type eq null`},
	{"gt with a boolean on a sub-attribute without a type", `emails[type gt true]`},
	{"a comparison on a complex attribute", `name eq "Alice"`},
	{"a comparison on a multi-valued complex attribute", `emails co "example"`},
	{"a schema URN inside a value path", `emails[` + fixtureSchema + `:value eq "a"]`},
	{"a sub-attribute inside a value path", `emails[value.x eq "a"]`},
	{"an unknown attribute inside not", `not (shoeSize pr)`},
	{"no operator", `userName`},
	{"no value", `userName eq`},
	{"an unterminated string", `userName eq "alice`},
	{"an unbalanced parenthesis", `(userName eq "alice"`},
	{"an unbalanced bracket", `emails[value eq "a"`},
	{"a trailing operator", `userName pr and`},
	{"a bad escape", `userName eq "a\qb"`},
	{"a NUL byte", "userName eq \"a\x00b\""},
	{"invalid UTF-8 in a name", "user\xffName pr"},
	{"an unknown operator", `userName like "a"`},
	{"only a value", `"alice"`},
	{"one level over the nesting bound", nested(scim.MaxFilterNesting + 1)},
	{"parentheses over the nesting bound", strings.Repeat("(", scim.MaxFilterNesting+1) + "active pr" + strings.Repeat(")", scim.MaxFilterNesting+1)},
	{"a long chain of and", strings.Repeat("active pr and ", scim.MaxFilterNesting+1) + "active pr"},
	{"10,000 levels of not", nested(10000)},
	{"one byte over the length bound", `userName eq "` + strings.Repeat("a", scim.MaxFilterLength+1-len(`userName eq ""`)) + `"`},
}

// TestUnitSCIMFilterRefusals: a malformed filter, an unknown attribute, an
// operator or a value the attribute's type does not admit, and a filter
// over a bound of research 45 SR-20 are each a 400 invalidFilter. Each
// bound is accepted exactly and refused one over.
func TestUnitSCIMFilterRefusals(t *testing.T) {
	for _, c := range filterRefusals {
		t.Run(c.name, func(t *testing.T) {
			_, err := scim.ParseFilter(c.filter, fixture)
			refused(t, err, http.StatusBadRequest, scim.TypeInvalidFilter)
		})
	}
	t.Run("at the bounds", func(t *testing.T) {
		atLength := `userName eq "` + strings.Repeat("a", scim.MaxFilterLength-len(`userName eq ""`)) + `"`
		if len(atLength) != scim.MaxFilterLength {
			t.Fatalf("the case is %d bytes", len(atLength))
		}
		for name, src := range map[string]string{
			"length":      atLength,
			"nesting":     nested(scim.MaxFilterNesting),
			"parentheses": strings.Repeat("(", scim.MaxFilterNesting) + "active pr" + strings.Repeat(")", scim.MaxFilterNesting),
			"and":         strings.Repeat("active pr and ", scim.MaxFilterNesting) + "active pr",
			// Brackets inside a string are text, not nesting.
			"brackets in a string": `userName eq "` + strings.Repeat("((", 40) + `\"[[" or userName eq "x"`,
		} {
			if _, err := scim.ParseFilter(src, fixture); err != nil {
				t.Errorf("%s at its bound: %v", name, err)
			}
		}
	})
	t.Run("the detail repeats at most 64 bytes of the request", func(t *testing.T) {
		long := strings.Repeat("a", 100)
		_, err := scim.ParseFilter(long+` eq "x"`, fixture)
		refused(t, err, http.StatusBadRequest, scim.TypeInvalidFilter)
		if strings.Contains(err.Error(), strings.Repeat("a", 65)) || !strings.Contains(err.Error(), strings.Repeat("a", 64)) {
			t.Errorf("the detail does not stop at 64 bytes: %v", err)
		}
	})
}
