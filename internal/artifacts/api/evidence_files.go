package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// EvidenceFolder is the folder at the root of a local or federated
// repository, and of a remote repository's cache, that the server keeps
// its evidence files in. Clients read it
// with the ordinary path permissions; no client request writes, moves or
// deletes it, and no search finds it. Only this folder at the root is
// reserved: libs/.evidence is an ordinary path, and so is .Evidence.
const EvidenceFolder = ".evidence"

// IsEvidencePath reports whether path is the folder at the repository
// root or anything below it. Slashes at either end are ignored.
func IsEvidencePath(path string) bool {
	path = strings.Trim(path, "/")
	return path == EvidenceFolder || strings.HasPrefix(path, EvidenceFolder+"/")
}

// EvidenceSubjectProperty is the property of every evidence file that
// names the path of the file it is about. A copy, move or restore that
// takes evidence to another path rewrites it; the evidence module reads it
// (its facts package) to rebuild a record.
const EvidenceSubjectProperty = "evidence.subject"

// EvidenceVerdictProperty is the property of an evidence document that
// holds what this server decided about its signature. It is the one
// property of an evidence file that never leaves the server: each member of
// a federated repository decides it for itself (P23 decision 72), so the
// item feed and a full synchronisation leave it out, and a change another
// member sends never sets it.
const EvidenceVerdictProperty = "evidence.verdict"

// EvidenceSubjectFolder is the folder that holds every evidence file about
// the file at subjectPath, whatever content the file had when the evidence
// was made: EvidenceFolder/<SHA-256 of the path>. It is found from the
// path alone, which is how a delete, copy, move or restore of a file takes
// its evidence along without reading what the evidence says. Below it is
// one folder for each content of the subject, named by that content's
// SHA-256. subjectPath is repository-relative without a leading slash, as
// an item's full path is: the hash is of exactly these bytes.
func EvidenceSubjectFolder(subjectPath string) string {
	sum := sha256.Sum256([]byte(subjectPath))
	return EvidenceFolder + "/" + hex.EncodeToString(sum[:])
}

// EntitiesFolder is the folder at the root of a repository that holds the
// placeholders evidence about entities is attached to. Unlike
// EvidenceFolder it is an ordinary folder.
const EntitiesFolder = ".entities"

// EntityPlaceholder is the path of the placeholder of the entity of a type
// with an id: EntitiesFolder/<type>/<shard>/<id>, the shard being the
// first two hexadecimal characters of the SHA-256 of the id.
func EntityPlaceholder(entityType, id string) string {
	sum := sha256.Sum256([]byte(id))
	return EntitiesFolder + "/" + entityType + "/" + hex.EncodeToString(sum[:1]) + "/" + id
}

// EvidenceSubject is a stored file evidence can be about, as
// EvidenceFiles.Subject and Locate find it.
type EvidenceSubject struct {
	// Repository is the local, federated or remote repository that holds
	// the file, a remote one in its cache: for Locate, the member of the
	// virtual repository asked. A remote repository is named by its own
	// key, also when the caller named its cache.
	Repository string
	Class      repo.Class
	// Path is repository-relative, without a leading slash.
	Path   string
	SHA256 string
	Size   int64
}

// EvidenceFile is a file below EvidenceFolder.
type EvidenceFile struct {
	Repository string
	// Path is repository-relative and below EvidenceFolder, such as
	// ".evidence/<a>/<b>/name.json".
	Path string
	// SHA256 names stored content when Content is nil. With Content it is
	// optional and, when set, must be Content's.
	SHA256 string
	// Size is set by the port when it returns a file; Put ignores it.
	Size int64
	// Content, when not nil, is the file's bytes.
	Content []byte
	// Properties are the properties the file is created with.
	Properties map[string][]string
	// CreatedBy is recorded as the file's creator and last modifier.
	CreatedBy string
}

// EvidenceFiles reads the files evidence is about and writes, reads and
// removes the files below EvidenceFolder, for the evidence module. It is
// the only writer of that folder (EvidenceGate refuses every client).
//
// Each call joins the transaction ctx carries. None checks a permission:
// the evidence module does that first, on the member Locate returns, so a
// caller that has not done so must not reach it.
//
// The writes are the server's own. They run no format hook, no include or
// exclude pattern, no worker and no edge refusal, and never use the trash
// can. They publish no artifact event, since a webhook or a worker must
// not see a file no client uploaded; they do report to the ItemFeed, so
// the other members of a federated repository receive the file.
//
// A repository that does not exist is kernel.ErrNotFound; a virtual one
// is kernel.ErrInvalid, except where Locate resolves it. A remote
// repository's files are those of its cache, and it may be named by its
// key or by its cache's ("<key>-cache"). No call fetches from an upstream:
// a file the cache does not hold is missing, and an evidence file is an
// item of the cache with no retrieval state. For Put, Open, SetProperties, Delete and
// DeleteFolder a path outside EvidenceFolder is kernel.ErrInvalid.
// PutEntity is the one write outside it.
type EvidenceFiles interface {
	// Subject returns the file at path of the repository. Nothing at path
	// is kernel.ErrNotFound; a folder there, and a path inside
	// EvidenceFolder, are kernel.ErrInvalid.
	Subject(ctx context.Context, repository, path string) (EvidenceSubject, error)
	// Locate is Subject, but resolves a virtual repository to the member
	// that holds the file.
	//
	// The members are asked in the storage API's order, nested virtual
	// repositories included, and the first member with a file at path
	// gives the answer, a remote member from its cache. A file no member
	// holds is kernel.ErrNotFound.
	Locate(ctx context.Context, repository, path string) (EvidenceSubject, error)
	// LockSubject is Subject, and holds the subject item's row lock until the
	// transaction in ctx ends. An overwrite of the file waits for that
	// transaction, so the digest returned stays the file's until then, and
	// two callers that lock one subject run one after the other. Outside a
	// transaction it locks nothing and is Subject.
	//
	// A file deleted or replaced by another item while the lock was taken is
	// read again; one that keeps changing is kernel.ErrConflict.
	LockSubject(ctx context.Context, repository, path string) (EvidenceSubject, error)
	// CurrentDigests returns the SHA-256 of the file at each of paths that
	// holds one, keyed by the path as given. A path with nothing, a folder
	// or a path inside EvidenceFolder has no entry. It is how a reader
	// tells evidence of a file's present content from evidence of content
	// since overwritten, for a page of records at a time.
	CurrentDigests(ctx context.Context, repository string, paths []string) (map[string]string, error)
	// File returns the evidence file at path with its SHA-256, size and
	// properties, without content. It reads the store only. Nothing at
	// path, a folder there, and a repository that is gone or holds no
	// evidence are kernel.ErrNotFound: to the reader of an
	// EvidenceFileEvent they all mean that the file is no longer there.
	File(ctx context.Context, repository, path string) (EvidenceFile, error)
	// Put creates the file f.Path of f.Repository, with the folders above
	// it, from f.Content or from the stored content f.SHA256 names. It is
	// kernel.ErrConflict when anything is at the path: evidence files are
	// never overwritten. Content the blob store does not hold, a SHA-256
	// that is not Content's, and neither given, are kernel.ErrInvalid.
	Put(ctx context.Context, f EvidenceFile) error
	// PutEntity stores an entity's placeholder and returns it as a subject.
	// Finding the same content is not an error; other content is
	// kernel.ErrConflict. It writes as Put does: no hook, gate or event, but
	// reported to the item feed.
	//
	// The placeholder is .entities/<type>/<shard>/<id>, the shard being the
	// first two hexadecimal characters of the SHA-256 of the id, and its
	// content is the id. The folder is an ordinary one: a client with the
	// rights may overwrite or delete a placeholder. A folder at the path,
	// and a file where a folder above it must go, are kernel.ErrConflict
	// too; so is losing a race with another call for the same entity, which
	// a second call in a new transaction finds stored. A type or an id that
	// is not one path segment, and a repository that is not local or
	// federated, are kernel.ErrInvalid.
	PutEntity(ctx context.Context, repository, entityType, id string) (EvidenceSubject, error)
	// Open returns the content of the file at path, which the caller
	// closes. Nothing at path, or a folder, is kernel.ErrNotFound.
	Open(ctx context.Context, repository, path string) (io.ReadCloser, error)
	// SetProperties sets the named properties of an evidence file; an empty
	// list removes one. It reports the change to the item feed.
	//
	// Nothing at path, or a folder, is kernel.ErrNotFound.
	SetProperties(ctx context.Context, repository, path string, set map[string][]string) error
	// Delete removes the file at path and releases its content. Nothing at
	// path is not an error; a folder there is kernel.ErrConflict. The
	// folders above it stay, as 7.x leaves them.
	Delete(ctx context.Context, repository, path string) error
	// DeleteFolder removes the folder at path, which may be EvidenceFolder
	// itself, with everything below it. Nothing at path is not an error; a
	// file there is kernel.ErrConflict.
	DeleteFolder(ctx context.Context, repository, path string) error
}
