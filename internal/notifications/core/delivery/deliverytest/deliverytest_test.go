package deliverytest_test

import (
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/notifications/core/delivery/deliverytest"
)

func TestUnitShape(t *testing.T) {
	want := `{"a":1,"b":{"c":"x","d":[{"e":true}]},"f":[],"g":null}`
	for got, msg := range map[string]string{
		`{"a":2,"b":{"c":"y","d":[{"e":false},{"e":true}]},"f":[1,"x"],"g":null}`: "",
		`{"a":2,"b":{"c":"y","d":[]},"f":[],"g":null}`:                            "",
		`{"b":{"c":"y","d":[]},"a":2,"f":[],"g":null}`:                            "want keys",
		`{"a":"2","b":{"c":"y","d":[]},"f":[],"g":null}`:                          "$.a: want number, got string",
		`{"a":2,"b":{"c":"y","d":[{"e":"no"}]},"f":[],"g":null}`:                  "$.b.d[0].e",
		`{"a":2,"b":{"c":"y","d":[]},"f":[],"g":null} {}`:                         "trailing data",
		`{"a":`:  "payload",
		`{1:2}`:  "payload",
		`[,]`:    "payload",
		`[1`:     "payload",
		`{"a":1`: "payload",
		`[{"a":`: "payload",
	} {
		err := deliverytest.Shape([]byte(want), []byte(got))
		switch {
		case msg == "" && err != nil:
			t.Errorf("%s: %v", got, err)
		case msg != "" && (err == nil || !strings.Contains(err.Error(), msg)):
			t.Errorf("%s: %v, want %q", got, err, msg)
		}
	}
	if err := deliverytest.Shape([]byte(`[`), []byte(`[]`)); err == nil || !strings.Contains(err.Error(), "fixture") {
		t.Errorf("bad fixture: %v", err)
	}
}

func TestUnitFixturesAreComplete(t *testing.T) {
	all, err := deliverytest.Fixtures()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range all {
		if f.Source == "" || f.UpdatedAt == "" || f.Domain == "" || len(f.EventTypes) == 0 || len(f.Inferred) == 0 {
			t.Errorf("%s lacks its provenance: %+v", f.Name, f)
		}
		for _, et := range f.EventTypes {
			got, err := deliverytest.For(f.Domain, et)
			if err != nil || got.Domain != f.Domain {
				t.Errorf("For(%s, %s) = %+v, %v", f.Domain, et, got, err)
			}
		}
		if err := deliverytest.Shape(f.Payload, f.Payload); err != nil {
			t.Errorf("%s: %v", f.Name, err)
		}
	}
	if _, err := deliverytest.For("artifact", "archived"); err == nil {
		t.Error("an undocumented event type has a fixture")
	}
}

func TestUnitVerify(t *testing.T) {
	body := []byte(`{"domain":"artifact"}`)
	// echo -n '{"domain":"artifact"}' | openssl sha256 -hmac "secret"
	const mac = "02fad612f8351c9ffd71b593503fd87fcc027937da977282ae081c75ab8204e3"
	if err := deliverytest.Verify("secret", body, "secret", false); err != nil {
		t.Error(err)
	}
	if err := deliverytest.Verify("secret", body, "other", false); err == nil {
		t.Error("a wrong secret verified")
	}
	if err := deliverytest.Verify("secret", body, mac, true); err != nil {
		t.Errorf("the documented openssl check's signature: %v", err)
	}
	if err := deliverytest.Verify("secret", []byte(`{"domain":"docker"}`), mac, true); err == nil {
		t.Error("another body's signature verified")
	}
}
