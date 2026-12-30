package register

import (
	"path"
	"strings"

	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
)

// EntitiesFolder is the folder of an entity repository that holds the
// placeholders evidence about entities is attached to.
const EntitiesFolder = ".entities"

// EntityPath is where the placeholder of the entity of a type with an id
// lies: .entities/<type>/<shard>/<id>, the shard being the first two
// hexadecimal characters of the SHA-256 of the id (ruling R2).
func EntityPath(entityType, id string) string {
	return path.Join(EntitiesFolder, entityType, hexSHA256(id)[:2], id)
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
// outside the entities folder. Where this does not hold the file stays
// and has no record, and is indexed again when it is moved back.
func Placed(s evidenceapi.Subject) bool {
	if s.Type == evidenceapi.SubjectEntity {
		return s.EntityType != "" && s.EntityID != "" && s.Path == EntityPath(s.EntityType, s.EntityID)
	}
	return s.Path != EntitiesFolder && !strings.HasPrefix(s.Path, EntitiesFolder+"/")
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
