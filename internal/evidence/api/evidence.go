package api

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// SubjectType is the kind of thing a piece of evidence is about.
type SubjectType string

// The subject types. JFrog also documents application_version; P25 adds it
// with the subject itself.
const (
	SubjectArtifact      SubjectType = "artifact"
	SubjectPackage       SubjectType = "package"
	SubjectBuild         SubjectType = "build"
	SubjectReleaseBundle SubjectType = "release_bundle"
	SubjectEntity        SubjectType = "entity"
)

// Subject is what a piece of evidence is about. Repository and Path name
// the file whose permissions decide who may create, read or revoke the
// evidence, whatever the type.
type Subject struct {
	Type                 SubjectType
	Repository           string // the repository that stores the subject, never a virtual one
	Path                 string // the subject file: a package's lead file, a build's document
	SHA256               string // lower-case hexadecimal
	Name, Version        string // a package's
	EntityType, EntityID string
	Project, Application string // an entity's scope; at most one is set
}

// Attachment is a file stored beside the signed document.
type Attachment struct{ Name, SHA256, Type, Path string }

// Evidence is one stored record: the subject, the signed document, what the
// document claims and what the server decided about its signature.
type Evidence struct {
	ID                                              string
	Subject                                         Subject
	Name, Path, SHA256                              string // the signed document
	Size                                            int64
	PredicateType, PredicateSlug, PredicateCategory string
	ProviderID, Stage                               string
	CreatedAt                                       time.Time
	CreatedBy                                       string
	Attachments                                     []Attachment
	Verdict                                         Verdict
	RevokedAt                                       time.Time // zero while not revoked
	RevokedBy                                       string
	// Generated marks evidence the server wrote itself. Only Recorder sets
	// it: nothing a client sends does, and its verdict is never decided
	// again (ruling R42).
	Generated bool
}

// SignatureResult is what checking the document's signature gave.
type SignatureResult string

// The signature results. SignatureUnchecked is a document whose signature
// the server had no means to check, such as one naming an unknown key.
const (
	SignatureValid     SignatureResult = "valid"
	SignatureInvalid   SignatureResult = "invalid"
	SignatureUnchecked SignatureResult = "unchecked"
)

// Reason says why a verdict is not verified.
type Reason string

// The reasons. A record of a Sigstore bundle stored before signer rules
// existed (SIG-04, #2768) holds a reason that is no longer listed here and
// that nothing writes any more: like every reason, it reads as not verified.
const (
	ReasonNoKeyID              Reason = "no_key_id"
	ReasonUnknownKey           Reason = "unknown_key"
	ReasonUnsupportedKey       Reason = "unsupported_key"
	ReasonSignatureMismatch    Reason = "signature_mismatch"
	ReasonNoTrustRoot          Reason = "no_trust_root"
	ReasonCertificateUntrusted Reason = "certificate_untrusted"
	ReasonSignerNotTrusted     Reason = "signer_not_trusted"
	// ReasonGenerated is evidence the server wrote, whose signature it does
	// not judge.
	ReasonGenerated Reason = "generated"
)

// Verdict is the server's decision about a document's signature, made once
// at upload (P23 ruling 64) and stored apart from the record so nothing
// that updates a record can change it.
type Verdict struct {
	Signature                             SignatureResult
	KeyAlias                              string // the keyid the document names, matched or not
	KeyFingerprint                        string // set only when a trusted key verified it
	SignerRule                            string // set only when a trusted signer rule matched
	CertificateIssuer, CertificateSubject string
	TrustRootDigest                       string
	Reason                                Reason // empty when verified
	DecidedAt                             time.Time
}

// Verified reports whether the evidence counts as verified: the signature
// is valid, no reason was recorded, and exactly one of a trusted key and a
// trusted signer rule vouches for it. KeyAlias is never read: it is the
// name the document gave, which can name a key the server does not hold
// (P23 ruling 61). The zero Verdict is not verified.
func (v Verdict) Verified() bool {
	return v.Signature == SignatureValid && v.Reason == "" &&
		(v.KeyFingerprint != "") != (v.SignerRule != "")
}

// Query selects evidence. An empty field matches any value; the fields
// that are set narrow the selection together.
type Query struct {
	Repository, Path, SHA256 string // the subject; empty matches any
	// Subjects keeps the evidence about one of these files; empty keeps
	// all. Reader.BySubjects sets it.
	Subjects []SubjectRef
	// Folder is the folder of the subject's path: nil matches any, "" is
	// the repository's root. A subject directly in the folder matches, one
	// further below does not.
	Folder *string
	// Name is the file name of the subject's path, in any folder.
	Name string
	// EntityType and EntityID are an entity's, as on Subject. Reader also
	// takes the reserved types, which no record holds: see Reader.
	EntityType, EntityID string
	Project, Application string // the entity's scope, as on Subject
	// Types keeps the evidence about a subject of one of the types; empty
	// keeps all.
	Types               []SubjectType
	DocumentSHA256      string
	DocumentName        string // the evidence file's name
	PredicateCategories []string
	PredicateType       string
	PredicateSlug       string
	CreatedBy           string
	ProviderID, Stage   string
	// Verified keeps the evidence whose Verdict.Verified is the value; nil
	// keeps both.
	Verified *bool
	// CreatedAfter and CreatedBefore bound CreatedAt, each included. The
	// zero time is no bound.
	CreatedAfter, CreatedBefore time.Time
	IncludeRevoked              bool
	Order                       Order
}

// SubjectRef names a file with the content it must have.
type SubjectRef struct{ Repository, Path, SHA256 string }

// OrderField is what a list is ordered by.
type OrderField string

// The order fields. OrderName is the evidence file's name. OrderVerified
// puts the unverified first when ascending.
const (
	OrderCreatedAt         OrderField = "created_at"
	OrderName              OrderField = "name"
	OrderPredicateCategory OrderField = "predicate_category"
	OrderPredicateType     OrderField = "predicate_type"
	OrderVerified          OrderField = "verified"
)

// Order is a list's order. The zero Order is by creation time, newest
// first. Every order ends with the id, ascending whatever the direction,
// so it is total and a cursor names one position. Text is compared byte by
// byte.
type Order struct {
	Field     OrderField // "" is OrderCreatedAt
	Ascending bool
}

// Valid reports whether the order names a field a list can be ordered by.
func (o Order) Valid() bool {
	switch o.Field {
	case "", OrderCreatedAt, OrderName, OrderPredicateCategory, OrderPredicateType, OrderVerified:
		return true
	}
	return false
}

// Match is a found record and the cursor that continues the list after it.
type Match struct {
	Evidence Evidence
	Cursor   string
}

// Document is what only the signed file holds.
type Document struct {
	// Predicate is the statement's predicate, a JSON object, byte for
	// byte as uploaded.
	Predicate json.RawMessage
	// Signatures are the envelope's, a bundle's taken from the envelope
	// inside it, in the document's order.
	Signatures []Signature
}

// Signature is one signature of a document. Sig is in standard base64,
// whichever of the two alphabets the client sent.
type Signature struct{ KeyID, Sig string }

// MaxDocuments is the most ids one Documents call takes, and the most
// subjects one BySubjects call does.
const MaxDocuments = 100

// MaxSubjectRecords is the most records one BySubjects call returns: a
// hundred for each of as many subjects as it takes. All of them are held at
// once, where a search holds one page.
const MaxSubjectRecords = 100 * MaxDocuments

// ErrTooManyRecords refuses a BySubjects call that would return more than
// MaxSubjectRecords. Only records the caller may read count, so it tells
// nothing of any other.
var ErrTooManyRecords = errors.New("the subjects have too many evidence records to read at once")

// ErrSubjectNotFound refuses a search for the evidence of a release bundle
// version the caller may not read. It does not say whether the version
// exists, which an empty answer to it and another to an unknown one would.
// The text is captured on JFrog 7.184.0.
var ErrSubjectNotFound = errors.New("subject not found")

// Reader reads evidence for the caller in ctx: every method answers only
// with records whose subject that caller may read, and refuses with
// kernel.ErrForbidden when ctx carries no permission decider.
//
// A record is returned only while the file at its subject's path has the
// record's subject digest (P23 ruling 62). Evidence of content since
// overwritten is hidden, not deleted: it shows again when the same content
// returns to the path. The file is compared at each read, so the answer is
// right at once after an overwrite or a deletion.
//
// A Query whose EntityType is reserved selects the evidence of what the
// type and EntityID name, as the entity routes do:
//
//   - artifact: the file at the path EntityID in Repository, which may be
//     virtual.
//   - package-version: the lead file of "<name>/versions/<version>" in
//     Repository.
//   - build-version: the document of "<name>/<number>[/<timestamp>]" in
//     Project, the default project when it is empty.
//   - release-bundle-version: the signed statement of "<name>/<version>" in
//     the storing repository of Project, the default project's when it is
//     empty.
//
// An empty EntityID selects every subject of the type in that scope:
// evidence stored with the type artifact or package, package, build, or
// release_bundle. An EntityID that names nothing, or nothing the caller may
// read, selects nothing, and so does a scope the type does not take; but a
// release bundle version the caller may not read is ErrSubjectNotFound,
// whether or not it exists. Any other EntityType is compared with the
// record's, as every field is.
type Reader interface {
	// BySubjects returns the evidence of each of subjects that q's other
	// filters keep and the caller may read, in q.Order; a subject without
	// any has no entry. The records are read together, in as many pages as
	// they fill, so the cost does not grow with the number of subjects.
	// More than MaxDocuments subjects is kernel.ErrInvalid, and more than
	// MaxSubjectRecords records is ErrTooManyRecords, without any of them.
	BySubjects(ctx context.Context, subjects []SubjectRef, q Query) (map[SubjectRef][]Evidence, error)
	// ByID returns one record, with its subject's Name and Version filled
	// where they are known: a build's and a release bundle's from the path
	// of its document, another file's from the package index when it belongs
	// to exactly one version.
	// An entity has neither.
	// A record that does not exist, one the caller may not read, one whose
	// subject's content was overwritten and, unless includeRevoked, a
	// revoked one all answer kernel.ErrNotFound, so an id does not disclose
	// that evidence exists.
	ByID(ctx context.Context, id string, includeRevoked bool) (Evidence, error)
	// Search returns one page of the records q selects, in q.Order, each
	// with the cursor that continues after it, and the cursor of the next
	// page, "" after the last. A page is short only at the end: records
	// the caller may not read never shorten it. A cursor belongs to its
	// order: one from another order, and an order that is not Valid, are
	// kernel.ErrInvalidCursor and kernel.ErrInvalid. Subjects' Name and
	// Version are as stored: empty except for a package's lead file.
	Search(ctx context.Context, q Query, p kernel.Page) (matches []Match, next string, err error)
	// Count counts the records Search would return over every page. It
	// reads every record q selects, since each is checked for the caller.
	Count(ctx context.Context, q Query) (int, error)
	// Documents returns the predicate and signatures of the evidence ids
	// name, read from the signed files, each file once. An id ByID would
	// not return with includeRevoked set has no entry. More than
	// MaxDocuments ids is kernel.ErrInvalid.
	Documents(ctx context.Context, ids []string) (map[string]Document, error)
}

// API is the evidence module's published surface. Recorder is nil in a
// module without evidence files.
type API struct {
	Reader   Reader
	Recorder Recorder
}
