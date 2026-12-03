package aql

import (
	"slices"
	"strings"
)

// Domain is a query's primary domain (research 22 §1.1).
type Domain int

// Primary domains. The zero value is items, so a Query built by hand
// searches items.
const (
	DomainItems Domain = iota
	DomainBuilds
	DomainPromotions
	DomainReleases
	DomainReleaseArtifacts
)

// String is the domain as a query spells it: "items", "builds",
// "build.promotions", "releases" or "release_artifacts". A value that names
// no domain reads as items, the zero value.
func (d Domain) String() string {
	switch d {
	case DomainBuilds:
		return "builds"
	case DomainPromotions:
		return "build.promotions"
	case DomainReleases:
		return "releases"
	case DomainReleaseArtifacts:
		return "release_artifacts"
	}
	return "items"
}

// Releases reports whether d is one of the release bundle domains, which
// are evaluated over a BundleReader's rows (SelectReleases), not by a
// store's search.
func (d Domain) Releases() bool { return d == DomainReleases || d == DomainReleaseArtifacts }

// rel is the domain a relation path reaches, named as paths name it:
// "artifact.module.build" from items steps through artifact and module to
// build.
type rel int

const (
	relItem rel = iota
	relBuild
	relPromotion
	relModule
	relArtifact
	relDependency
	relRelease
	relReleaseArtifact
)

// rel is the domain of the rows d finds.
func (d Domain) rel() rel {
	switch d {
	case DomainBuilds:
		return relBuild
	case DomainPromotions:
		return relPromotion
	case DomainReleases:
		return relRelease
	case DomainReleaseArtifacts:
		return relReleaseArtifact
	}
	return relItem
}

// table is the table, and the SQL alias, of the rows d finds.
func (d Domain) table() string {
	switch d {
	case DomainBuilds:
		return "builds"
	case DomainPromotions:
		return "build_promotions"
	}
	return "items"
}

var relNames = map[string]rel{
	"item": relItem, "build": relBuild, "promotion": relPromotion,
	"module": relModule, "artifact": relArtifact, "dependency": relDependency,
	"release": relRelease, "release_artifact": relReleaseArtifact,
}

// relSteps lists where a relation path may step from each domain. An item
// is related to the build artifacts and dependencies with its SHA-1, which
// is how Artifactory joins them (its AqlTableGraph links nodes.sha1_actual
// to both); every other step follows the build-info document's structure.
var relSteps = map[rel][]rel{
	relItem:       {relArtifact, relDependency},
	relArtifact:   {relModule, relItem},
	relDependency: {relModule, relItem},
	relModule:     {relBuild, relArtifact, relDependency},
	relBuild:      {relModule, relPromotion},
	relPromotion:  {relBuild},
}

// releaseSteps lists where a relation path may step from the release
// domains (aql-entities-fields-reference names release and item as path
// names): a version to its artifacts and back, and an artifact to the item
// at its path and back, as Artifactory's AqlTableGraph links
// artifact_bundles, bundle_files and nodes. An item reached from a release
// row steps no further into the builds.
var releaseSteps = map[rel][]rel{
	relRelease:         {relReleaseArtifact},
	relReleaseArtifact: {relRelease, relItem},
	relItem:            {relReleaseArtifact},
}

// itemReleaseSteps are the steps an items, builds or build.promotions
// query takes into the release domains: from an item to the release
// artifacts at its path, and on to their version. The 7.x AQL architecture
// diagram draws Item and Release Artifact linked both ways
// (artifactory-query-language), and Item is one node whichever path
// reaches it, as in 6.20, whose grammar offers release_artifact from every
// item a path names (ItemDomainsElement, which BuildArtifactDomainsElement
// and BuildDependenciesDomainsElement step into). So the found item and an
// item a build path reaches, artifact.item or module.artifact.item, both
// step there. A release path steps no further: the release rows are read
// from the releases module and bound in memory (BindReleases), not joined
// in a store's SQL, and only the item a path reaches binds them.
var itemReleaseSteps = map[rel][]rel{
	relItem:            {relReleaseArtifact},
	relReleaseArtifact: {relRelease},
}

// steps is the step table of paths from the primary domain primary.
func steps(primary rel) map[rel][]rel {
	if primary.isRelease() {
		return releaseSteps
	}
	return relSteps
}

// canStep reports whether a relation path from primary, at domain at, may
// step on to next.
func canStep(primary, at, next rel) bool {
	if slices.Contains(steps(primary)[at], next) {
		return true
	}
	return !primary.isRelease() && slices.Contains(itemReleaseSteps[at], next)
}

// isRelease reports whether r is a release domain.
func (r rel) isRelease() bool { return r == relRelease || r == relReleaseArtifact }

// relFields are the fields of the build domains by kind (research 22
// §1.1); item fields are fieldKinds. A dependency's name is its id, and its
// scope its scopes joined with commas, as Artifactory stores them
// (BuildStoreServiceImpl writes dependency.getId() and the scope set
// delimited by ","): build-info dependencies carry an id, not a name.
var relFields = map[rel]map[string]kind{
	relBuild: {
		"url": kindText, "name": kindText, "number": kindText, "created": kindTime,
		"created_by": kindText, "modified": kindTime, "modified_by": kindText,
		"started": kindTime, "repo": kindText,
	},
	relPromotion: {
		"created": kindTime, "created_by": kindText, "status": kindText, "repo": kindText,
		"comment": kindText, "user": kindText,
	},
	relModule:   {"name": kindText},
	relArtifact: {"name": kindText, "type": kindText, "sha1": kindText, "md5": kindText},
	relDependency: {
		"name": kindText, "scope": kindText, "type": kindText, "sha1": kindText, "md5": kindText,
	},
	// The fields of aql-entities-fields-reference's "Release Domain
	// Fields" and "Release Artifact Fields". It types created a String;
	// Artifactory 6.20 declares it a date (AqlPhysicalFieldEnum
	// releaseBundleCreated), which is how it is compared here, so $before
	// and $last work on it as on a build's.
	relRelease: {
		"name": kindText, "version": kindText, "status": kindText, "created": kindTime,
		"signature": kindText, "type": kindText, "storing_repo": kindText, "keep": kindNumber,
		"source_service_id": kindText,
	},
	relReleaseArtifact: {"path": kindText},
}

// buildFieldOrder, promotionFieldOrder, releaseFieldOrder and
// releaseArtifactFieldOrder are the order results render the fields of a
// builds, build.promotions, releases and release_artifacts query:
// alphabetical, because Artifactory's result rows serialise their
// properties alphabetically (AqlRestResult.Row), as "build.<field>",
// "build.promotion.<field>", "release.<field>" and
// "release_artifact.<field>".
var (
	buildFieldOrder = []string{
		"created", "created_by", "modified", "modified_by", "name", "number", "repo",
		"started", "url",
	}
	promotionFieldOrder = []string{"comment", "created", "created_by", "repo", "status", "user"}
	releaseFieldOrder   = []string{
		"created", "keep", "name", "signature", "source_service_id", "status", "storing_repo",
		"type", "version",
	}
	releaseArtifactFieldOrder = []string{"path"}
)

// fieldKind returns the kind of field f of r.
func (r rel) fieldKind(f string) (kind, bool) {
	if r == relItem {
		k, ok := fieldKinds[Field(f)]
		return k, ok
	}
	k, ok := relFields[r][f]
	return k, ok
}

// hasProperties reports whether r's rows carry properties: items, builds
// and modules do (research 22 §1.1).
func (r rel) hasProperties() bool { return r == relItem || r == relBuild || r == relModule }

// splitPath reads the relation path at the start of a criterion key, from
// the domain from: "artifact.module.build.name" from items is the path
// "artifact.module.build", reaching a build, and the rest "name". The rest
// is a field, "@<key>", "property.key" or "property.value"; a property key
// may itself contain dots. stepped is false when the key starts with no
// step from.
func splitPath(from rel, key string) (path string, to rel, rest string, stepped bool) {
	to, rest = from, key
	var taken []string
	for {
		seg, after, more := strings.Cut(rest, ".")
		next, ok := relNames[seg]
		if !more || !ok || !canStep(from, to, next) {
			break
		}
		taken = append(taken, seg)
		to, rest = next, after
	}
	return strings.Join(taken, "."), to, rest, len(taken) > 0
}

// pathRel is the domain a path from the primary domain reaches: the domain
// its last step names.
func pathRel(primary rel, path string) rel {
	if path == "" {
		return primary
	}
	return relNames[path[strings.LastIndexByte(path, '.')+1:]]
}

// parentPath is the path one step shorter.
func parentPath(path string) string {
	if i := strings.LastIndexByte(path, '.'); i >= 0 {
		return path[:i]
	}
	return ""
}

// under reports whether path is at or below dead.
func under(path, dead string) bool {
	return path == dead || strings.HasPrefix(path, dead+".")
}
