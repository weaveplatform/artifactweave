package ecosystem

import (
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/agentpackages"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/agentplugins"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/aieditorextensions"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/alpine"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/ansible"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/bazelmodules"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/bower"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/cargo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/chef"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/cocoapods"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/composer"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/conan"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/conda"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/cran"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/debian"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/gems"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/generic"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/gitlfs"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/golang"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/helm"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/hex"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/huggingface"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/luarocks"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/machinelearning"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/maven"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/nix"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/npm"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/nuget"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/opkg"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/pub"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/puppet"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/pypi"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/releasebundles"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/rpm"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/skills"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/swift"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraform"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraformbackend"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/vagrant"
)

// Settings are the server-wide options of the formats that take any, from
// the configuration (decision 0009), each format's in a field of its own.
// The zero value is every format's default, which is 7.x's. A format's
// handler carries its settings, so every write that reaches it through an
// item service built with Settings.For applies them, whichever route the
// write came by.
type Settings struct {
	// Conda is the conda format's: conda.shards_enabled, which adds CEP-16
	// sharded repodata beside the classic indexes.
	Conda conda.Settings
	// Debian is the Debian format's: debian.metadata_validation.
	Debian debian.Settings
	// Go is the Go format's: the checksum database proxy's go.sumdb keys.
	Go    golang.Settings
	Maven maven.Settings
	// Helm is the classic Helm protocol's URL mode (decision 0039).
	Helm helm.Settings
	// NPM is the npm format's (decision 0034).
	NPM npm.Settings
	// PyPI is the PyPI format's (decision 0037).
	PyPI pypi.Settings
	// TerraformBackend is the Terraform backend format's (decision 0041).
	TerraformBackend terraformbackend.Settings
}

// handlers are the formats with handlers of their own, each with the test
// for the package types it serves. A format adds one line here.
var handlers = []struct {
	serves  func(repo.PackageType) bool
	handler func(Settings) format.Handler
}{
	{
		aieditorextensions.Serves,
		func(Settings) format.Handler {
			return aieditorextensions.Handler{}
		},
	},
	{alpine.Serves, func(Settings) format.Handler { return alpine.Handler{} }},
	{chef.Serves, func(Settings) format.Handler { return chef.Handler{} }},
	{ansible.Serves, func(Settings) format.Handler { return ansible.Handler{} }},
	{bazelmodules.Serves, func(Settings) format.Handler { return bazelmodules.Handler{} }},
	{bower.Serves, func(Settings) format.Handler { return bower.Handler{} }},
	{cargo.Serves, func(Settings) format.Handler { return cargo.Handler{} }},
	{cocoapods.Serves, func(Settings) format.Handler { return cocoapods.Handler{} }},
	{composer.Serves, func(Settings) format.Handler { return composer.Handler{} }},
	{conan.Serves, func(Settings) format.Handler { return conan.Handler{} }},
	{conda.Serves, func(s Settings) format.Handler { return conda.Handler{Settings: s.Conda} }},
	{cran.Serves, func(Settings) format.Handler { return cran.Handler{} }},
	{agentpackages.Serves, func(Settings) format.Handler { return agentpackages.Handler{} }},
	{agentplugins.Serves, func(Settings) format.Handler { return agentplugins.Handler{} }},
	{debian.Serves, func(s Settings) format.Handler { return debian.Handler{Settings: s.Debian} }},
	{gems.Serves, func(Settings) format.Handler { return gems.Handler{} }},
	{gitlfs.Serves, func(Settings) format.Handler { return gitlfs.Handler{} }},
	{docker.Serves, func(Settings) format.Handler { return docker.Handler{} }},
	{golang.Serves, func(Settings) format.Handler { return golang.Handler{} }},
	{helm.Serves, func(s Settings) format.Handler { return helm.Handler{IndexChanged: s.Helm.IndexChanged} }},
	{hex.Serves, func(Settings) format.Handler { return hex.Handler{} }},
	{huggingface.Serves, func(Settings) format.Handler { return huggingface.Handler{} }},
	{luarocks.Serves, func(Settings) format.Handler { return luarocks.Handler{} }},
	{machinelearning.Serves, func(Settings) format.Handler { return machinelearning.Handler{} }},
	{maven.Serves, func(Settings) format.Handler { return maven.Handler{} }},
	{nix.Serves, func(Settings) format.Handler { return nix.Handler{} }},
	{npm.Serves, func(s Settings) format.Handler { return npm.Handler{Settings: s.NPM} }},
	{nuget.Serves, func(Settings) format.Handler { return nuget.Handler{} }},
	{opkg.Serves, func(Settings) format.Handler { return opkg.Handler{} }},
	{pypi.Serves, func(s Settings) format.Handler { return pypi.Handler{Settings: s.PyPI} }},
	{puppet.Serves, func(Settings) format.Handler { return puppet.Handler{} }},
	{pub.Serves, func(Settings) format.Handler { return pub.Handler{} }},
	{releasebundles.Serves, func(Settings) format.Handler { return releasebundles.Handler{} }},
	{rpm.Serves, func(Settings) format.Handler { return rpm.Handler{} }},
	{skills.Serves, func(Settings) format.Handler { return skills.Handler{} }},
	{swift.Serves, func(Settings) format.Handler { return swift.Handler{} }},
	{vagrant.Serves, func(Settings) format.Handler { return vagrant.Handler{} }},
	{terraform.Serves, func(Settings) format.Handler { return terraform.Handler{} }},
	{terraformbackend.Serves, func(s Settings) format.Handler {
		return terraformbackend.Handler{Settings: s.TerraformBackend}
	}},
}

// For returns the format of a package type with s applied. A type is
// generic until its format lands: generic keeps no package index.
func (s Settings) For(t repo.PackageType) format.Handler {
	for _, h := range handlers {
		if h.serves(t) {
			return h.handler(s)
		}
	}
	return generic.Handler{}
}

// For returns the format of a package type with its default settings.
func For(t repo.PackageType) format.Handler { return Settings{}.For(t) }
