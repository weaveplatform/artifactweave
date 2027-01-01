package nugethttp

import (
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/generic"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// A remote's include and exclude patterns are written for the paths 7.184.0
// caches at, which are not this package's own: every .nupkg at the root,
// under the id in the case the request used, and the documents below
// .nuGetV3/ and .nuget/. NuGet ids are case-insensitive and a v3 client asks
// for them in lower case, so an exclude judges a package under both its
// lower-case id and the id its publisher wrote. 7.184.0 refused the
// registration of newtonsoft.json.bson for **/Newtonsoft.*/** [I: for the
// .nupkg and the reverse case]. An exclude also judges a .nupkg at
// remotePackagePath, where this package keeps it: 7.184.0 has no such path,
// but a pattern written for it has always refused here, and must not stop
// without a word.

// remotePackage is the binary a feed or a registration names.
type remotePackage struct {
	target string
	checks kernel.Checksums
	// published is the id as its publisher wrote it, "" when the upstream
	// gives only a version list.
	published string
	// legacy is a v2 download, whose client asks for the published id.
	legacy bool
}

func remoteFileName(id, version string) string { return id + "." + version + ".nupkg" }

// names are the file name 7.184.0 caches p under for a package's lower-case
// id, and the name in the other case, which only the excludes judge: an
// include that matches the first admits the package.
func (p remotePackage) names(id, version string) (policy, other string) {
	published := p.published
	if published == "" {
		published = id
	}
	policy, other = remoteFileName(id, version), remoteFileName(published, version)
	if p.legacy {
		return other, policy
	}
	return policy, other
}

// judged sets the paths r, a read of version of p, takes its policy at.
func (p remotePackage) judged(r source.Resource, id, version string) source.Resource {
	policy, other := p.names(id, version)
	r.PolicyPath, r.ExcludePaths = policy, []string{other, remotePackagePath(id, version)}
	return r
}

// check applies c's download policy to version of p, as its download does.
func (p remotePackage) check(c repo.Config, id, version string) error {
	path := remotePackagePath(id, version)
	return p.judged(source.Resource{}, id, version).CheckPolicy(c, path) //nolint:wrapcheck // the refusal is the answer
}

// checkRegistration refuses a package's registration that c's excludes name.
// Its includes do not apply, as one that names packages alone would take
// every document with it [I].
func checkRegistration(c repo.Config, hv hive, id string) error {
	return excluded(c, ".nuGetV3/"+hv.path+"/"+id+"/index.json")
}

// checkFeed refuses a package's own v2 feed, FindPackagesById() or an entry,
// that c's excludes name, as checkRegistration does. 7.184.0 keeps it in a
// folder of a hash of the query it does not document; ours stands for it.
func checkFeed(c repo.Config, id, target string) error {
	return excluded(c, ".nuget/"+id+"/"+shortHash(target)+"/feed")
}

// excluded is c's refusal of a document at path as the router answers it,
// which a virtual repository still passes over. The router knows no bare
// refusal: it would answer one 500.
func excluded(c repo.Config, path string) error {
	return pkgroute.SourceError(generic.CheckExcluded(c, path), false) //nolint:wrapcheck // the refusal is the answer
}

// publishedID is the id the registration's own entries carry.
func publishedID(vs []remoteVersion) string {
	if len(vs) == 0 {
		return ""
	}
	return stringField(objectField(vs[0].entry, "catalogEntry"), "id")
}
