package layout_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/layout"
)

func TestUnitFolderPrefixesDistinguishKnownAbsentAndFilenameTokens(t *testing.T) {
	module := layout.Values{layout.TokenOrg: "org.acme", layout.TokenModule: "lib"}
	for _, tc := range []struct {
		name, folder string
		bound        layout.Values
	}{
		{"maven-2-default", "org/acme/lib", module},
		{"gradle-default", "org.acme/lib", module},
		{"ivy-default", "org.acme/lib", module},
		{"maven-1-default", "org.acme", layout.Values{layout.TokenOrg: "org.acme"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := bundled(t, tc.name).FolderPrefixes(module)[0]
			if got.Path != tc.folder || !reflect.DeepEqual(got.Bound, tc.bound) {
				t.Fatal(got)
			}
		})
	}
	values := layout.Values{
		layout.TokenOrg: "org.acme", layout.TokenModule: "lib", layout.TokenBaseRev: "1.0",
		layout.TokenFolderItegRev: "", layout.TokenFileItegRev: "",
	}
	l := bundled(t, "maven-2-default")
	prefix := l.FolderPrefixes(values)[0]
	if prefix.Path != "org/acme/lib/1.0" || prefix.Bound[layout.TokenBaseRev] != "1.0" {
		t.Fatal("known release did not reach its folder", prefix)
	}
	delete(values, layout.TokenFolderItegRev)
	prefix = l.FolderPrefixes(values)[0]
	if prefix.Path != "org/acme/lib" || prefix.Bound[layout.TokenBaseRev] != "" {
		t.Fatal("unknown snapshot suffix fabricated a version folder", prefix)
	}
	values[layout.TokenFolderItegRev] = "SNAPSHOT"
	if got := l.FolderPrefixes(values)[0]; got.Path != "org/acme/lib/1.0-SNAPSHOT" {
		t.Fatal(got)
	}
	if got := bundled(t, "gradle-default").FolderPrefixes(values)[0]; got.Bound[layout.TokenBaseRev] != "" {
		t.Fatal("incompatible snapshot grammar accepted", got)
	}
	if got := bundled(t, "simple-default").FolderPrefixes(values)[0]; got.Bound[layout.TokenBaseRev] != "" {
		t.Fatal("filename revision became folder authority", got)
	}
}

func TestUnitFolderPrefixesValidateTokenExpressions(t *testing.T) {
	def := layout.Definition{
		Name:                  "build folders",
		ArtifactPathPattern:   `[org]/([build<\d+>]/)[module].[ext]`,
		DescriptorPathPattern: `metadata/([build<\d+>]/)[module].xml`,
	}
	l := compile(t, def)
	for _, tc := range []struct{ value, artifact, descriptor string }{
		{"27", "acme/27", "metadata/27"},
		{"27x", "acme", "metadata"},
		{"x27", "acme", "metadata"},
	} {
		got := l.FolderPrefixes(layout.Values{
			layout.TokenOrg: "acme", "build": tc.value, layout.TokenModule: "lib", layout.TokenExt: "jar",
		})
		if len(got) != 2 || got[0].Path != tc.artifact || got[1].Path != tc.descriptor || !got[1].Descriptor {
			t.Errorf("FolderPrefixes for build %q = %v", tc.value, got)
		}
	}
	def.DescriptorPathPattern = "[module]/[folderItegRev]/descriptor.xml"
	def.FolderIntegrationRevisionRegExp = "("
	if _, err := layout.Compile(def); !errors.Is(err, layout.ErrPattern) {
		t.Fatalf("invalid descriptor token expression: got %v, want ErrPattern", err)
	}
}

func TestUnitFolderPrefixesNestedOptionalAbsence(t *testing.T) {
	l := compile(
		t,
		layout.Definition{
			Name:                "nested",
			ArtifactPathPattern: "[org]/([module](-[classifier])/)[baseRev]/file.[ext]",
		},
	)
	values := layout.Values{
		layout.TokenOrg:        "org.acme",
		layout.TokenModule:     "lib",
		layout.TokenClassifier: "",
		layout.TokenBaseRev:    "1.0",
	}
	got := l.FolderPrefixes(values)[0]
	if got.Path != "org.acme/lib/1.0" || got.Bound[layout.TokenModule] != "lib" {
		t.Fatal("absent nested group omitted module directory", got)
	}
	values[layout.TokenModule] = ""
	delete(values, layout.TokenClassifier)
	got = l.FolderPrefixes(values)[0]
	if got.Path != "org.acme/1.0" {
		t.Fatal("known absent outer group required unknown nested token", got)
	}
}
