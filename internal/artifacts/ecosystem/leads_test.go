package ecosystem

import (
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
)

// The captured answers of research 46, "Package lead files", as this
// server serves them. leadKinds has its own lists, so that a type moved in
// one place alone fails.
var (
	indexedLeadTypes = []repo.PackageType{
		"agentpackages", "agentplugins", "alpine", "ansible", "bower", "chef", "cocoapods", "conan", "conda",
		"cran", "debian", "docker", "gems", "go", "gradle", "helm", "helmoci", "hex", "huggingfaceml",
		"luarocks", "machinelearning", "maven", "nix", "npm", "nuget", "oci", "opkg", "puppet", "pypi", "rpm",
		"sbt", "skills", "swift", "terraform", "terraformbackend", "vagrant",
	}
	foundLeadTypes       = []repo.PackageType{"bazelmodules", "cargo", "composer", "generic"}
	unsupportedLeadTypes = []repo.PackageType{
		"aieditorextensions", "gitlfs", "ivy", "jetbrainsplugins", "nimmodel", "p2", "pub", "vcs",
	}
	// exceptedLeadTypes are repositories of the server's own records, of
	// which nothing was captured: they answer as a missing package.
	exceptedLeadTypes = []repo.PackageType{"releasebundles", "buildinfo", "distribution"}
)

// TestUnitLeadFileClassifiesEveryType: every package type a repository of
// any class may have is in exactly one list, and is served by that list's
// rule. A new package type fails here until someone classifies it.
func TestUnitLeadFileClassifiesEveryType(t *testing.T) {
	if a, b, c := len(indexedLeadTypes), len(foundLeadTypes), len(unsupportedLeadTypes); a != 36 || b != 4 || c != 8 {
		t.Fatalf("the lists hold %d, %d and %d types; want 36, 4 and 8", a, b, c)
	}
	want := map[repo.PackageType][]format.LeadKind{}
	for kind, types := range map[format.LeadKind][]repo.PackageType{
		format.LeadIndexed: indexedLeadTypes, format.LeadFound: foundLeadTypes,
		format.LeadUnsupported: unsupportedLeadTypes, format.LeadNone: exceptedLeadTypes,
	} {
		for _, p := range types {
			want[p] = append(want[p], kind)
		}
	}
	served := map[repo.PackageType]bool{}
	for _, class := range []repo.Class{repo.Local, repo.Remote, repo.Virtual, repo.Federated} {
		types := repo.AllowedPackageTypes(class)
		if len(types) == 0 {
			t.Fatalf("class %s allows no package type", class)
		}
		for _, p := range types {
			served[p] = true
		}
	}
	for p := range served {
		if len(want[p]) != 1 {
			t.Errorf("package type %s is in %d lists; classify it in exactly one", p, len(want[p]))
		}
	}
	for p, kinds := range want {
		if !served[p] && !slices.Contains(exceptedLeadTypes, p) {
			t.Errorf("%s is classified, but no repository may have it", p)
		}
		if got := LeadKindOf(p); len(kinds) != 1 || got != kinds[0] {
			t.Errorf("LeadKindOf(%s) = %d, want %v", p, got, kinds)
		}
	}
	for p := range leadKinds {
		if len(want[p]) == 0 {
			t.Errorf("leadKinds has %s, which no list holds", p)
		}
	}
	for _, p := range indexedLeadTypes {
		if !hasCleanupLead(For(p)) {
			t.Errorf("%s reuses its cleanup lead, but its format has none", p)
		}
	}
	if got := LeadKindOf("unheard-of"); got != format.LeadNone {
		t.Errorf("LeadKindOf of an unknown type = %d, want LeadNone", got)
	}
}

// TestUnitLeadFileRulesAreNotCleanupRules: the four types without a package
// index have a lead file rule and no cleanup lead, so cleanup selects from
// them as it did.
func TestUnitLeadFileRulesAreNotCleanupRules(t *testing.T) {
	for _, p := range foundLeadTypes {
		h := For(p)
		if _, ok := h.(format.LeadFinder); !ok {
			t.Errorf("the %s format is no format.LeadFinder", p)
		}
		if hasCleanupLead(h) {
			t.Errorf("the %s format has a cleanup lead", p)
		}
	}
}

func hasCleanupLead(h format.Handler) bool {
	_, plain := h.(format.CleanupLeadResolver)
	_, layout := h.(format.CleanupLayoutLeadResolver)
	return plain || layout
}

// TestUnitLeadFileNames: a PyPI or NuGet name in any spelling its client
// takes becomes the index's, and no other type's name is changed.
func TestUnitLeadFileNames(t *testing.T) {
	for _, tc := range []struct {
		packageType repo.PackageType
		name, want  string
	}{
		{repo.PyPI, "My_Pkg", "my-pkg"},
		{repo.PyPI, "my.-_pkg", "my-pkg"},
		{repo.PyPI, "my-pkg", "my-pkg"},
		{repo.NuGet, "Foo.Bar", "foo.bar"},
		{repo.NuGet, "Foo_Bar", "foo_bar"},
		{repo.NPM, "My_Pkg", "My_Pkg"},
		{repo.Generic, "My_Pkg", "My_Pkg"},
		{"unheard-of", "My_Pkg", "My_Pkg"},
	} {
		if got := LeadNameOf(tc.packageType, tc.name); got != tc.want {
			t.Errorf("LeadNameOf(%s, %q) = %q, want %q", tc.packageType, tc.name, got, tc.want)
		}
	}
}
