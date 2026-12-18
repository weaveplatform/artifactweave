package nixhttp

import (
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	nixfmt "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/nix"
)

// TestUnitProjectScopedNarNames holds the archive name a project-scoped
// Nix remote reads: the shared repository's nar/<hash>/<file> is validated
// as nar/<file> and fetched back at the nested name; any other remote's
// narinfo and archive path are left as they are.
func TestUnitProjectScopedNarNames(t *testing.T) {
	on := true
	scoped := repo.Config{
		Key: "beta-nix", Class: repo.Remote, PackageType: repo.Nix, ProjectKey: "beta",
		ProjectScopedReadUpstream: &on, UpstreamRepoKey: "alpha-nix",
	}
	plain := repo.Config{Key: "nix", Class: repo.Remote, PackageType: repo.Nix, URL: "https://cache.example"}
	hash := strings.Repeat("a", 32)
	nested := []byte("StorePath: /nix/store/" + hash + "-demo\nURL: nar/" + hash + "/file.nar.xz\nCompression: xz\n")
	flat := "StorePath: /nix/store/" + hash + "-demo\nURL: nar/file.nar.xz\nCompression: xz\n"
	if got := string(flatArchive(scoped, nested, hash+".narinfo")); got != flat {
		t.Fatalf("scoped narinfo = %q", got)
	}
	for name, got := range map[string][]byte{
		"another remote": flatArchive(plain, nested, hash+".narinfo"),
		"another path":   flatArchive(scoped, nested, "nix-cache-info"),
	} {
		if string(got) != string(nested) {
			t.Errorf("%s: changed to %q", name, got)
		}
	}
	info := nixfmt.Info{StorePath: "/nix/store/" + hash + "-demo", URL: "nar/file.nar.xz"}
	if got := upstreamArchive(scoped, info); got != "nar/"+hash+"/file.nar.xz" {
		t.Fatalf("scoped archive = %q", got)
	}
	if got := upstreamArchive(plain, info); got != info.URL {
		t.Fatalf("plain archive = %q", got)
	}
	if got := upstreamArchive(scoped, nixfmt.Info{StorePath: "/nix/store/short", URL: "nar/x"}); got != "nar/x" {
		t.Fatalf("short store path = %q", got)
	}
}
