package remote

import (
	"net/url"
	"reflect"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

func scopedRemote(typ repo.PackageType, upstream string) repo.Config {
	on := true
	return repo.Config{
		Key: "beta-remote", Class: repo.Remote, PackageType: typ, ProjectKey: "beta",
		ProjectScopedReadUpstream: &on, UpstreamRepoKey: upstream,
	}
}

// TestUnitSourceURLNamesTheSharedRepositorysClientRoot pins every package
// type's root: each must be the path its pkgroute.Protocol is mounted at, or
// /artifactory/<key> for the types whose clients read the repository path.
func TestUnitSourceURLNamesTheSharedRepositorysClientRoot(t *testing.T) {
	const b = ProjectSourceBase + "/artifactory/"
	for typ, want := range map[repo.PackageType]string{
		repo.NPM: b + "api/npm/alpha-up", repo.Docker: b + "api/docker/alpha-up",
		repo.OCI: b + "api/docker/alpha-up", repo.HelmOCI: b + "api/docker/alpha-up",
		repo.PyPI: b + "api/pypi/alpha-up", repo.NuGet: b + "api/nuget/alpha-up",
		repo.Go: b + "api/go/alpha-up", repo.Helm: b + "api/helm/alpha-up",
		repo.Gems: b + "api/gems/alpha-up", repo.Composer: b + "api/composer/alpha-up",
		repo.Conan: b + "api/conan/alpha-up", repo.Cargo: b + "api/cargo/alpha-up/index",
		repo.Conda: b + "api/conda/alpha-up", repo.CocoaPods: b + "api/pods/alpha-up",
		repo.Terraform: b + "api/terraform/alpha-up", repo.Bower: b + "api/bower/alpha-up",
		repo.Chef: b + "api/chef/alpha-up", repo.Puppet: b + "api/puppet/alpha-up",
		repo.Pub: b + "api/pub/alpha-up", repo.Swift: b + "api/swift/alpha-up",
		repo.Hex: b + "api/hex/alpha-up", repo.Ansible: b + "api/ansible/alpha-up",
		repo.BazelModules: b + "api/bazelmodules/alpha-up", repo.LuaRocks: b + "api/luarocks/alpha-up",
		repo.GitLFS: b + "api/lfs/alpha-up", repo.Nix: b + "api/nix/alpha-up",
		repo.VCS: b + "api/vcs/alpha-up", repo.HuggingFaceML: b + "api/huggingfaceml/alpha-up",
		repo.AIEditorExtensions: b + "api/aieditorextensions/alpha-up/_apis/public/gallery",
		repo.JetBrainsPlugins:   b + "api/jetbrainsplugins/alpha-up", repo.NIMModel: b + "api/nimmodel/alpha-up",
		repo.Maven: b + "alpha-up", repo.Gradle: b + "alpha-up", repo.Generic: b + "alpha-up",
		repo.Debian: b + "alpha-up", repo.RPM: b + "alpha-up", repo.Alpine: b + "alpha-up",
		repo.Opkg: b + "alpha-up", repo.P2: b + "alpha-up", repo.Cran: b + "alpha-up",
	} {
		if got := SourceURL(scopedRemote(typ, "alpha-up")); got != want {
			t.Errorf("%s: SourceURL = %q, want %q", typ, got, want)
		}
	}
	if got := SourceURL(scopedRemote(repo.Generic, "alpha up")); got != b+"alpha%20up" {
		t.Errorf("an unescaped key: %q", got)
	}
	plain := repo.Config{Key: "r", Class: repo.Remote, PackageType: repo.NPM, URL: "https://registry.example/"}
	if SourceURL(plain) != plain.URL || !reflect.DeepEqual(SourceConfig(plain), plain) {
		t.Fatal("a remote with a url changed")
	}
}

// TestUnitSourceConfigDerivesEveryUpstreamSetting holds the settings beside
// url that a type's remote code reads: each leads to the shared repository's
// own route, and deriving twice changes nothing.
func TestUnitSourceConfigDerivesEveryUpstreamSetting(t *testing.T) {
	const b = ProjectSourceBase + "/artifactory/api/"
	for _, tc := range []struct {
		typ   repo.PackageType
		check func(repo.Config) bool
	}{
		{repo.PyPI, func(c repo.Config) bool {
			return c.PyPIRegistryURL == b+"pypi/alpha-up" && c.PyPIRepositorySuffix == "simple"
		}},
		{repo.NuGet, func(c repo.Config) bool {
			return c.V3FeedURL == b+"nuget/v3/alpha-up/index.json" && c.SymbolServerURL == b+"nuget/v3/alpha-up" &&
				c.FeedContextPath != nil && *c.FeedContextPath == "" &&
				c.DownloadContextPath != nil && *c.DownloadContextPath == "Download"
		}},
		{repo.Composer, func(c repo.Config) bool { return c.ComposerRegistryURL == b+"composer/alpha-up" }},
		{repo.CocoaPods, func(c repo.Config) bool {
			return c.PodsCdnURL == b+"pods/alpha-up" && c.ExternalDependenciesEnabled != nil &&
				*c.ExternalDependenciesEnabled &&
				reflect.DeepEqual(c.ExternalDependenciesPatterns, []string{b + "pods/alpha-up/**"})
		}},
		{repo.Terraform, func(c repo.Config) bool {
			return c.TerraformRegistryURL == b+"terraform/alpha-up" && c.TerraformProvidersURL == b+"terraform/alpha-up"
		}},
		{repo.Bower, func(c repo.Config) bool {
			return c.VCSGitProvider == repo.ArtifactoryVCS && c.BowerRegistryURL == b+"bower/alpha-up"
		}},
		{repo.VCS, func(c repo.Config) bool { return c.VCSGitProvider == repo.ArtifactoryVCS && c.VCSGitDownloadURL == "" }},
		{repo.Generic, func(c repo.Config) bool { return c.URL == ProjectSourceBase+"/artifactory/alpha-up" }},
	} {
		c := scopedRemote(tc.typ, "alpha-up")
		c.VCSGitProvider, c.VCSGitDownloadURL = "GITHUB", "https://elsewhere.example/{0}"
		if tc.typ == repo.Generic {
			c.VCSGitProvider, c.VCSGitDownloadURL = "", ""
		}
		got := SourceConfig(c)
		if !tc.check(got) || got.URL != SourceURL(c) {
			t.Errorf("%s: SourceConfig = %+v", tc.typ, got)
		}
		if again := SourceConfig(got); !reflect.DeepEqual(again, got) {
			t.Errorf("%s: SourceConfig of its result changed it", tc.typ)
		}
	}
}

// TestUnitSourceURLStaysOnTheProjectSourceHost holds that every derived URL
// is on the reserved host the in-process transport answers.
func TestUnitSourceURLStaysOnTheProjectSourceHost(t *testing.T) {
	for _, typ := range []repo.PackageType{repo.NPM, repo.Generic, repo.AIEditorExtensions} {
		u, err := url.Parse(SourceURL(scopedRemote(typ, "alpha-up")))
		if err != nil || u.Host != ProjectSourceHost || u.Scheme != "http" {
			t.Fatalf("%s: %v %v", typ, u, err)
		}
	}
	peer, err := ParseSmartPeer(scopedRemote(repo.Generic, "alpha-up"))
	if err != nil || peer.Repository != "alpha-up" || peer.BaseURL != ProjectSourceBase+"/artifactory" {
		t.Fatalf("smart peer of a project-scoped remote: %+v %v", peer, err)
	}
}
