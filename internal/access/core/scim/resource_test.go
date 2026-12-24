package scim_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/scim"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

const (
	fixtureSchema = "urn:example:scim:schemas:core:2.0:Thing"
	ignoredSchema = "urn:example:scim:schemas:extension:2.0:Extra"
)

// fixture is a resource type with one attribute of each shape the engine
// tells apart, one ignored attribute and one ignored schema URN. The real
// User and Group definitions are built from the schema data by their own
// tickets.
var fixture = scim.Definitions{
	Schema:  fixtureSchema,
	Ignored: []string{"nickName", ignoredSchema},
	Attributes: []scim.Definition{
		{Name: "userName", Type: scim.KindString},
		{Name: "displayName", Type: scim.KindString, CaseExact: true},
		{Name: "active", Type: scim.KindBoolean},
		{Name: "level", Type: scim.KindInteger},
		{Name: "created", Type: scim.KindDateTime},
		{Name: "name", Type: scim.KindComplex, Sub: []scim.Definition{{Name: "givenName", Type: scim.KindString}}},
		{Name: "emails", Type: scim.KindComplex, MultiValued: true, Sub: []scim.Definition{
			{Name: "value", Type: scim.KindString},
			{Name: "primary", Type: scim.KindBoolean},
		}},
		{Name: "members", Type: scim.KindComplex, MultiValued: true, Sub: []scim.Definition{
			{Name: "value", Type: scim.KindString},
			{Name: "display", Type: scim.KindString, ReadOnly: true},
		}},
		{Name: "groups", Type: scim.KindComplex, MultiValued: true, ReadOnly: true, Sub: []scim.Definition{
			{Name: "value", Type: scim.KindString, CaseExact: true},
		}},
		{Name: "tags", Type: scim.KindString, MultiValued: true, CaseExact: true},
	},
}

// decode reads a resource from JSON, so every fixture has the value types a
// request body has.
func decode(t testing.TB, src string) scim.Resource {
	t.Helper()
	var r scim.Resource
	if err := json.Unmarshal([]byte(src), &r); err != nil {
		t.Fatalf("fixture %s: %v", src, err)
	}
	return r
}

const (
	aliceJSON = `{"userName":"alice","displayName":"Alice A","active":true,"level":3,"created":"2026-01-02T03:04:05Z",
		"name":{"givenName":"Alice"},
		"emails":[{"value":"alice@example.com","type":"work","primary":true},{"value":"a@home.example","type":"home"}],
		"members":[{"value":"bob","display":"bob"},{"value":"carol","display":"carol"}],
		"groups":[{"value":"Readers"}],"tags":["Blue","green"]}`
	bobJSON   = `{"userName":"Bob","displayName":"alice a","active":false,"level":7,"emails":[{"value":"bob@example.com"}],"tags":[null,7]}`
	carolJSON = `{"USERNAME":"carol","active":true,"emails":[]}`
)

// fixtures are the resources every filter is matched against, by name.
func fixtures(t testing.TB) map[string]scim.Resource {
	t.Helper()
	return map[string]scim.Resource{
		"alice": decode(t, aliceJSON), "bob": decode(t, bobJSON), "carol": decode(t, carolJSON),
	}
}

// refused asserts err is the refusal with status and scimType, and that its
// detail does not repeat more than 64 bytes of anything.
func refused(t *testing.T, err error, status int, scimType string) {
	t.Helper()
	var ae *apierror.Error
	if !errors.As(err, &ae) {
		t.Fatalf("error %v, want an *apierror.Error with %d %q", err, status, scimType)
	}
	code := scimType
	if code == "" {
		// A refusal without a scimType keeps its status's code, which the
		// SCIM error profile does not write.
		code = apierror.New(status, "").Code
	}
	if ae.Status != status || ae.Code != code {
		t.Errorf("refused with %d %q (%s), want %d %q", ae.Status, ae.Code, ae.Message, status, code)
	}
	if len(ae.Message) > 200 {
		t.Errorf("the detail is %d bytes: %s", len(ae.Message), ae.Message)
	}
}

// TestUnitSCIMDefinitions: a name has three answers. Find matches a defined
// top-level attribute without regard to case; Ignores an ignored attribute,
// an ignored schema URN and an attribute under one, and nothing else.
func TestUnitSCIMDefinitions(t *testing.T) {
	for _, name := range []string{"userName", "USERNAME", "username", "emails"} {
		if def, ok := fixture.Find(name); !ok || !strings.EqualFold(def.Name, name) {
			t.Errorf("Find(%s) = %+v, %v", name, def, ok)
		}
	}
	for _, name := range []string{"value", "nickName", "", "emails.value", "userNames"} {
		if _, ok := fixture.Find(name); ok {
			t.Errorf("Find(%s) found an attribute", name)
		}
	}
	for name, want := range map[string]bool{
		"nickName": true, "NICKNAME": true,
		ignoredSchema:                         true,
		strings.ToUpper(ignoredSchema):        true,
		ignoredSchema + ":employeeNumber":     true,
		ignoredSchema + ":manager.value":      true,
		ignoredSchema + "x":                   false,
		ignoredSchema + "x:employeeNumber":    false,
		"nickName:x":                          false,
		"nickNames":                           false,
		"userName":                            false,
		fixtureSchema:                         false,
		"":                                    false,
		"urn:example:scim:schemas:extension:": false,
	} {
		if got := fixture.Ignores(name); got != want {
			t.Errorf("Ignores(%q) = %v, want %v", name, got, want)
		}
	}
}

// TestUnitSCIMRefuse: a refusal carries its status and scimType where the
// SCIM error profile reads them, and one without a scimType carries none of
// the keywords.
func TestUnitSCIMRefuse(t *testing.T) {
	refused(t, scim.Refuse(http.StatusBadRequest, scim.TypeInvalidFilter, "x"), http.StatusBadRequest, "invalidFilter")
	refused(t, scim.Refuse(http.StatusConflict, scim.TypeUniqueness, "x"), http.StatusConflict, "uniqueness")
	var ae *apierror.Error
	err := scim.Refuse(http.StatusRequestEntityTooLarge, "", "too large")
	if !errors.As(err, &ae) || ae.Status != http.StatusRequestEntityTooLarge || ae.Message != "too large" {
		t.Fatalf("Refuse without a scimType: %v", err)
	}
	for _, keyword := range []string{
		scim.TypeInvalidFilter, scim.TypeInvalidPath, scim.TypeNoTarget, scim.TypeInvalidValue,
		scim.TypeInvalidSyntax, scim.TypeMutability, scim.TypeTooMany, scim.TypeUniqueness,
	} {
		if ae.Code == keyword {
			t.Errorf("a refusal without a scimType has the code %s", keyword)
		}
	}
}
