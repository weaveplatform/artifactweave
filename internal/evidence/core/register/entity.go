package register

import (
	"regexp"
	"strings"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
)

// EntitiesFolder is the folder of an entity repository that holds the
// placeholders evidence about entities is attached to.
const EntitiesFolder = artifactsapi.EntitiesFolder

// EntityPath is where the placeholder of the entity of a type with an id
// lies: .entities/<type>/<shard>/<id>, the shard being the first two
// hexadecimal characters of the SHA-256 of the id (ruling R2).
func EntityPath(entityType, id string) string {
	return artifactsapi.EntityPlaceholder(entityType, id)
}

// EntityRepository is the key of the repository that holds the entities
// of a type in scope, a project or an application: <scope>-<type>-entity,
// and <type>-entity without a scope.
func EntityRepository(scope, entityType string) string {
	if scope == "" {
		return entityType + "-entity"
	}
	return scope + "-" + entityType + "-entity"
}

// Placed reports whether evidence about s may have a record: whether s is
// still what the signed statement names (ruling R23).
//
// A placeholder's digest comes from the entity's id alone, so a copy of it
// to another type's folder, or of an ordinary file into the entities
// folder, keeps the digest the statement signed while the path now claims
// something else. The record's subject is read from the file's properties
// and its path, and neither is signed. So a record of type entity exists
// only at the path its own type and id give, and any other record only
// outside the entities folder. A record about a version's statement in a
// storing repository, and no other, is of type release_bundle: the type
// decides whose permissions are asked, the bundle's or the file's. Where
// this does not hold the file stays and has no record, and is indexed again
// when it is moved back.
func Placed(s evidenceapi.Subject) bool {
	if s.Type == evidenceapi.SubjectEntity {
		return s.EntityType != "" && s.EntityID != "" && s.Path == EntityPath(s.EntityType, s.EntityID)
	}
	_, _, statement := artifactsapi.ManifestOf(s.Repository, s.Path)
	if s.Type == evidenceapi.SubjectReleaseBundle {
		return statement
	}
	return !statement && !InEntities(s.Path)
}

// Scoped returns s with its project and application kept only where the
// repository that holds it is that scope's repository for the entity's
// type, and empty elsewhere: the repository says whose entity it is, not
// the record the file was copied with.
func Scoped(s evidenceapi.Subject) evidenceapi.Subject {
	if s.Project != "" && s.Repository != EntityRepository(s.Project, s.EntityType) {
		s.Project = ""
	}
	if s.Application != "" && s.Repository != EntityRepository(s.Application, s.EntityType) {
		s.Application = ""
	}
	return s
}

// The entity types that name something this server already stores, or will
// in a later phase. Any other type is free: the server keeps a placeholder
// for its entities.
const (
	TypeArtifact             = "artifact"
	TypePackageVersion       = "package-version"
	TypeBuildVersion         = "build-version"
	TypeReleaseBundleVersion = "release-bundle-version"
	TypeApplicationVersion   = "application-version"
)

// fileDigest is the digest member of a statement about a file.
const fileDigest = "sha256"

// maxEntityType is the most characters a free entity's type has [I].
const maxEntityType = 64

var entitySegment = regexp.MustCompile(`^[-_.A-Za-z0-9]+$`)

// segment reports whether s is one path segment of the characters JFrog
// documents for an entity's type and id.
func segment(s string) bool { return entitySegment.MatchString(s) && s != "." && s != ".." }

// FreeType reports whether entityType can be the type of an entity the
// server keeps a placeholder for. "sha256" cannot [I]: the statement about
// such an entity, {"sha256": "<id>"}, would read as one about a file.
func FreeType(entityType string) bool {
	switch entityType {
	case TypeArtifact, TypePackageVersion, TypeBuildVersion, TypeReleaseBundleVersion, TypeApplicationVersion, fileDigest:
		return false
	}
	return segment(entityType) && len(entityType) <= maxEntityType
}

// FreeID reports whether id can be the id of such an entity.
func FreeID(id string) bool { return segment(id) }

// EntityDigest is the SHA-256 of an entity's placeholder, whose content is
// the entity's id.
func EntityDigest(id string) string { return hexSHA256(id) }

// InEntities reports whether p is EntitiesFolder or below it.
func InEntities(p string) bool {
	return p == EntitiesFolder || strings.HasPrefix(p, EntitiesFolder+"/")
}

// EntityOf returns the type and id of the entity whose placeholder p is
// the path of. ok is false for every other path.
func EntityOf(p string) (entityType, id string, ok bool) {
	rest, below := strings.CutPrefix(p, EntitiesFolder+"/")
	parts := strings.Split(rest, "/")
	if !below || len(parts) != 3 || !FreeType(parts[0]) || !FreeID(parts[2]) || EntityPath(parts[0], parts[2]) != p {
		return "", "", false
	}
	return parts[0], parts[2], true
}

// StatementDigest is the digest a statement about s gives its subject:
// {"<type>": "<id>"} for an entity, and the file's SHA-256 for anything
// else.
func StatementDigest(s evidenceapi.Subject) map[string]string {
	if s.Type == evidenceapi.SubjectEntity {
		return map[string]string{s.EntityType: s.EntityID}
	}
	return map[string]string{fileDigest: s.SHA256}
}

// Names reports whether digest, a signed statement's subject digest, names
// s. An entity's must be its type and id exactly and hold nothing else, so
// a statement cannot name an entity and a file, or two entities, at once.
// A file's needs its SHA-256, in either case, and may hold other digests.
//
// It is the one place this is decided: whoever attaches a document to a
// subject, a create or an import, asks here.
func Names(s evidenceapi.Subject, digest map[string]string) bool {
	if s.Type == evidenceapi.SubjectEntity {
		return len(digest) == 1 && s.EntityID != "" && digest[s.EntityType] == s.EntityID
	}
	return s.SHA256 != "" && strings.EqualFold(digest[fileDigest], s.SHA256)
}

// versionsPart separates the name and version in a package version's id.
const versionsPart = "/versions/"

// PackageVersion splits the id of a package-version,
// "<name>/versions/<version>", at the last separator, since a name may
// hold one of its own.
func PackageVersion(id string) (name, version string, ok bool) {
	i := strings.LastIndex(id, versionsPart)
	if i <= 0 || i+len(versionsPart) == len(id) {
		return "", "", false
	}
	return id[:i], id[i+len(versionsPart):], true
}

// minTimestamp is the fewest digits a build's start time has: seconds have
// had ten since 2001.
const minTimestamp = 10

// BuildVersion splits the id of a build-version, "<name>/<number>" or
// "<name>/<number>/<timestamp>". A name may hold slashes, so the last
// segment is a timestamp only when it is ten or more digits and at least
// two segments come before it; else it is the number [I].
func BuildVersion(id string) (name, number, started string, ok bool) {
	parts := strings.Split(id, "/")
	if last := parts[len(parts)-1]; len(parts) > 2 && len(last) >= minTimestamp && strings.Trim(last, "0123456789") == "" {
		started, parts = last, parts[:len(parts)-1]
	}
	number = parts[len(parts)-1]
	name = strings.Join(parts[:len(parts)-1], "/")
	if name == "" || number == "" {
		return "", "", "", false
	}
	return name, number, started, true
}

// ReleaseBundleVersion splits the id of a release-bundle-version,
// "<name>/<version>": neither holds a slash.
func ReleaseBundleVersion(id string) (name, version string, ok bool) {
	name, version, found := strings.Cut(id, "/")
	if !found || name == "" || version == "" || strings.Contains(version, "/") {
		return "", "", false
	}
	return name, version, true
}
