package remote

import (
	"net/url"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// ProjectSourceHost is the host of a project-scoped remote's upstream URL.
// The name is reserved (RFC 2606), so no resolver answers it: a request for
// it that left the in-process transport would fail rather than reach
// another server.
const ProjectSourceHost = "project-source.invalid"

// ProjectSourceBase is the base URL the shared repository's own routes
// write into what they answer a project-scoped remote, which the in-process
// transport sends as the base URL override, so that links in metadata lead
// back to the transport.
const ProjectSourceBase = "http://" + ProjectSourceHost

// projectRoots is, for each package type whose clients do not read a
// repository at /artifactory/<key>, the API root this server serves that
// type's repositories under, the URL a remote pointing at another
// Artifactory is given for it: /artifactory/api/<root><key><suffix>. Each
// root is the type's pkgroute.Protocol Name (Git LFS is "lfs", CocoaPods
// "pods"). Maven-family, generic, Debian, RPM, Alpine, opkg, P2 and CRAN
// clients read /artifactory/<key>, so they have none.
var projectRoots = map[repo.PackageType]struct{ root, suffix string }{
	repo.NPM:                {"npm", ""},
	repo.Docker:             {"docker", ""},
	repo.OCI:                {"docker", ""},
	repo.HelmOCI:            {"docker", ""},
	repo.PyPI:               {"pypi", ""},
	repo.NuGet:              {"nuget", ""},
	repo.Go:                 {"go", ""},
	repo.Helm:               {"helm", ""},
	repo.Gems:               {"gems", ""},
	repo.Composer:           {"composer", ""},
	repo.Conan:              {"conan", ""},
	repo.Cargo:              {"cargo", "/index"},
	repo.Conda:              {"conda", ""},
	repo.CocoaPods:          {"pods", ""},
	repo.Terraform:          {"terraform", ""},
	repo.Bower:              {"bower", ""},
	repo.Chef:               {"chef", ""},
	repo.Puppet:             {"puppet", ""},
	repo.Pub:                {"pub", ""},
	repo.Swift:              {"swift", ""},
	repo.Hex:                {"hex", ""},
	repo.Ansible:            {"ansible", ""},
	repo.BazelModules:       {"bazelmodules", ""},
	repo.LuaRocks:           {"luarocks", ""},
	repo.GitLFS:             {"lfs", ""},
	repo.Nix:                {"nix", ""},
	repo.VCS:                {"vcs", ""},
	repo.HuggingFaceML:      {"huggingfaceml", ""},
	repo.AIEditorExtensions: {"aieditorextensions", "/_apis/public/gallery"},
	repo.JetBrainsPlugins:   {"jetbrainsplugins", ""},
	repo.NIMModel:           {"nimmodel", ""},
}

// SourceURL is the upstream URL a remote reads: its configured url, or for a
// project-scoped remote, which has none, the client root of the shared
// repository on this server under ProjectSourceBase (projectRoots).
func SourceURL(c repo.Config) string {
	if !c.ProjectScoped() {
		return c.URL
	}
	key := url.PathEscape(c.UpstreamRepoKey)
	r, ok := projectRoots[c.PackageType]
	if !ok {
		return ProjectSourceBase + "/artifactory/" + key
	}
	return ProjectSourceBase + "/artifactory/api/" + r.root + "/" + key + r.suffix
}

// SourceConfig is c as its format's remote code reads it: for a
// project-scoped remote, its url and every other upstream setting its
// type's code reads set to the shared repository's routes on this server,
// as a remote pointing at another Artifactory is configured; any other c
// unchanged. The saved configuration keeps none of them (#487, owner
// decision 4), so they are derived here wherever a request or a source
// read takes a remote's configuration, and SourceConfig of its own result
// is that result.
func SourceConfig(c repo.Config) repo.Config {
	if !c.ProjectScoped() {
		return c
	}
	c.URL = SourceURL(c)
	key := url.PathEscape(c.UpstreamRepoKey)
	switch c.PackageType {
	case repo.PyPI:
		c.PyPIRegistryURL, c.PyPIRepositorySuffix = c.URL, "simple"
	case repo.NuGet:
		v3 := ProjectSourceBase + "/artifactory/api/nuget/v3/" + key
		// An empty feed context addresses the url itself, which is the
		// shared repository's V2 root; its downloads are under Download.
		feed, download := "", "Download"
		c.V3FeedURL, c.SymbolServerURL = v3+"/index.json", v3
		c.FeedContextPath, c.DownloadContextPath = &feed, &download
	case repo.Composer:
		c.ComposerRegistryURL = c.URL
	case repo.CocoaPods:
		// A shared repository's pod specs name source archives under its
		// own root, which a CocoaPods remote follows only as an allowed
		// external dependency.
		on := true
		c.PodsCdnURL = c.URL
		c.ExternalDependenciesEnabled, c.ExternalDependenciesPatterns = &on, []string{c.URL + "/**"}
	case repo.Terraform:
		c.TerraformRegistryURL, c.TerraformProvidersURL = c.URL, c.URL
	case repo.Bower:
		c.VCSGitProvider, c.BowerRegistryURL = repo.ArtifactoryVCS, c.URL
	case repo.VCS:
		c.VCSGitProvider, c.VCSGitDownloadURL = repo.ArtifactoryVCS, ""
	}
	return c
}
