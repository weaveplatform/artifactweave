package ecosystem

import (
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/nuget"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/pypi"
)

// leadKinds classifies every package type by its lead file, as 7.x was
// captured to answer each (research 46, "Package lead files"). The kinds are
// listed rather than read off the handlers: ivy and pub have a cleanup lead
// and still answer 501, and generic's rule is embedded in every handler. A
// type in no list is LeadNone; TestUnitLeadFileClassifiesEveryType fails
// for a new one until it is classified here.
var leadKinds = func() map[repo.PackageType]format.LeadKind {
	out := map[repo.PackageType]format.LeadKind{}
	for kind, types := range map[format.LeadKind][]repo.PackageType{
		format.LeadIndexed: {
			repo.AgentPackages, repo.AgentPlugins, repo.Alpine, repo.Ansible, repo.Bower, repo.Chef,
			repo.CocoaPods, repo.Conan, repo.Conda, repo.Cran, repo.Debian, repo.Docker, repo.Gems,
			repo.Go, repo.Gradle, repo.Helm, repo.HelmOCI, repo.Hex, repo.HuggingFaceML, repo.LuaRocks,
			repo.MachineLearning, repo.Maven, repo.Nix, repo.NPM, repo.NuGet, repo.OCI, repo.Opkg,
			repo.Puppet, repo.PyPI, repo.RPM, repo.SBT, repo.Skills, repo.Swift, repo.Terraform,
			repo.TerraformBackend, repo.Vagrant,
		},
		format.LeadFound: {repo.BazelModules, repo.Cargo, repo.Composer, repo.Generic},
		format.LeadUnsupported: {
			repo.AIEditorExtensions, repo.GitLFS, repo.Ivy, repo.JetBrainsPlugins, repo.NIMModel,
			repo.P2, repo.Pub, repo.VCS,
		},
	} {
		for _, t := range types {
			out[t] = kind
		}
	}
	return out
}()

// LeadKindOf returns how the lead file of a package type is found.
func LeadKindOf(t repo.PackageType) format.LeadKind { return leadKinds[t] }

// LeadNameOf returns name as the package index of type t keeps it, by the
// function the index itself is written with. pip and NuGet take several
// spellings for one package, and jf sends the one its user typed. Every
// other name is returned as it is: elsewhere two spellings may be two
// packages, and evidence must not be attached to the wrong one.
func LeadNameOf(t repo.PackageType, name string) string {
	switch t {
	case repo.PyPI:
		return pypi.Normalize(name)
	case repo.NuGet:
		return nuget.PackageName(name)
	}
	return name
}
