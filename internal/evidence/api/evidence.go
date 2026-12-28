package api

import (
	"context"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// SubjectType is the kind of thing a piece of evidence is about.
type SubjectType string

// The subject types. JFrog also documents release_bundle and
// application_version; P24 and P25 add them with the subjects themselves.
const (
	SubjectArtifact SubjectType = "artifact"
	SubjectPackage  SubjectType = "package"
	SubjectBuild    SubjectType = "build"
	SubjectEntity   SubjectType = "entity"
)

// Subject is what a piece of evidence is about. Repository and Path name
// the file whose permissions decide who may create, read or revoke the
// evidence, whatever the type.
type Subject struct {
	Type                 SubjectType
	Repository           string // the repository that stores the subject, never a virtual one
	Path                 string // the subject file: a package's lead file, a build's document
	SHA256               string // lower-case hexadecimal
	Name, Version        string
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

// The reasons. ReasonBundleUnchecked is what a Sigstore bundle is stored
// with until signer rules can judge it (SIG-04, #2768).
const (
	ReasonNoKeyID              Reason = "no_key_id"
	ReasonUnknownKey           Reason = "unknown_key"
	ReasonUnsupportedKey       Reason = "unsupported_key"
	ReasonSignatureMismatch    Reason = "signature_mismatch"
	ReasonNoTrustRoot          Reason = "no_trust_root"
	ReasonCertificateUntrusted Reason = "certificate_untrusted"
	ReasonSignerNotTrusted     Reason = "signer_not_trusted"
	ReasonBundleUnchecked      Reason = "bundle_unchecked"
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

// Query selects evidence. An empty field matches any value.
type Query struct {
	Repository, Path, SHA256 string // the subject; empty matches any
	DocumentSHA256           string
	PredicateCategories      []string
	IncludeRevoked           bool
}

// Reader reads evidence for the caller in ctx: every method answers only
// with records whose subject that caller may read, and refuses with
// kernel.ErrForbidden when ctx carries no permission decider. Order is
// newest first, then by id, ascending.
type Reader interface {
	// ByID returns one record. A record that does not exist, one the caller
	// may not read and, unless includeRevoked, a revoked one all answer
	// kernel.ErrNotFound, so an id does not disclose that evidence exists.
	ByID(ctx context.Context, id string, includeRevoked bool) (Evidence, error)
	// Search returns one page of the records q selects and the cursor of
	// the next page, "" after the last. A page is short only at the end:
	// records the caller may not read never shorten it.
	Search(ctx context.Context, q Query, p kernel.Page) ([]Evidence, string, error)
	// Count counts the records Search would return over every page.
	Count(ctx context.Context, q Query) (int, error)
}

// API is the evidence module's published surface.
type API struct{ Reader Reader }
