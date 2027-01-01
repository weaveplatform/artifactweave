package facts

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// The properties of an evidence file. Subject is on attachments too.
const (
	// Subject is also read by the artifacts module, which rewrites it when
	// it takes a file's evidence to another path.
	Subject = artifactsapi.EvidenceSubjectProperty
	Record  = "evidence.record"
	// Verdict is the one property a federated member never sends or takes
	// (artifactsapi.EvidenceVerdictProperty): each member writes its own.
	Verdict = artifactsapi.EvidenceVerdictProperty
	// Revocation is written when the evidence is revoked and removed when
	// it is reactivated (EVD-05, #2773).
	Revocation = "evidence.revocation"
)

// revocation is the JSON of the Revocation property.
type revocation struct {
	RevokedBy string    `json:"revoked_by,omitempty"`
	RevokedAt time.Time `json:"revoked_at"`
}

// record is the JSON of the Record property.
type record struct {
	SubjectType       string       `json:"subject_type"`
	SubjectName       string       `json:"subject_name,omitempty"`
	SubjectVersion    string       `json:"subject_version,omitempty"`
	EntityType        string       `json:"entity_type,omitempty"`
	EntityID          string       `json:"entity_id,omitempty"`
	Project           string       `json:"project,omitempty"`
	Application       string       `json:"application,omitempty"`
	PredicateType     string       `json:"predicate_type"`
	PredicateSlug     string       `json:"predicate_slug"`
	PredicateCategory string       `json:"predicate_category,omitempty"`
	ProviderID        string       `json:"provider_id,omitempty"`
	Stage             string       `json:"stage,omitempty"`
	CreatedBy         string       `json:"created_by,omitempty"`
	CreatedAt         time.Time    `json:"created_at"`
	Attachments       []attachment `json:"attachments,omitempty"`
	// Generated restores evidenceapi.Evidence.Generated when a record is
	// made again from its file.
	Generated bool `json:"generated,omitempty"`
}

type attachment struct {
	Name     string `json:"name,omitempty"`
	SHA256   string `json:"sha256"`
	Type     string `json:"type,omitempty"`
	FileName string `json:"file_name"`
}

// verdict is the JSON of the Verdict property.
type verdict struct {
	Signature          string     `json:"signature"`
	KeyAlias           string     `json:"key_alias,omitempty"`
	KeyFingerprint     string     `json:"key_fingerprint,omitempty"`
	SignerRule         string     `json:"signer_rule,omitempty"`
	CertificateIssuer  string     `json:"certificate_issuer,omitempty"`
	CertificateSubject string     `json:"certificate_subject,omitempty"`
	TrustRootDigest    string     `json:"trust_root_digest,omitempty"`
	Reason             string     `json:"reason,omitempty"`
	DecidedAt          *time.Time `json:"decided_at,omitempty"`
}

// Of returns the properties of e's document.
func Of(e evidenceapi.Evidence) map[string][]string {
	s, v := e.Subject, e.Verdict
	rec := record{
		SubjectType: string(s.Type), SubjectName: s.Name, SubjectVersion: s.Version,
		EntityType: s.EntityType, EntityID: s.EntityID, Project: s.Project, Application: s.Application,
		PredicateType: e.PredicateType, PredicateSlug: e.PredicateSlug, PredicateCategory: e.PredicateCategory,
		ProviderID: e.ProviderID, Stage: e.Stage, CreatedBy: e.CreatedBy, CreatedAt: e.CreatedAt.UTC(),
		Generated: e.Generated,
	}
	for _, a := range e.Attachments {
		rec.Attachments = append(rec.Attachments, attachment{
			Name: a.Name, SHA256: a.SHA256, Type: a.Type, FileName: path.Base(a.Path),
		})
	}
	props := map[string][]string{
		Subject: {s.Path},
		Record:  {encode(rec)},
		Verdict: {verdictOf(v)},
	}
	if !e.RevokedAt.IsZero() {
		props[Revocation] = OfRevocation(e.RevokedBy, e.RevokedAt)[Revocation]
	}
	return props
}

// verdictOf is the Verdict property's value for v.
func verdictOf(v evidenceapi.Verdict) string {
	ver := verdict{
		Signature: string(v.Signature), KeyAlias: v.KeyAlias, KeyFingerprint: v.KeyFingerprint,
		SignerRule: v.SignerRule, CertificateIssuer: v.CertificateIssuer, CertificateSubject: v.CertificateSubject,
		TrustRootDigest: v.TrustRootDigest, Reason: string(v.Reason),
	}
	if !v.DecidedAt.IsZero() {
		at := v.DecidedAt.UTC()
		ver.DecidedAt = &at
	}
	return encode(ver)
}

// OfRevocation returns the property a revocation by the user by at the
// time at sets on the document.
func OfRevocation(by string, at time.Time) map[string][]string {
	return map[string][]string{Revocation: {encode(revocation{RevokedBy: by, RevokedAt: at.UTC()})}}
}

// OfVerdict returns the property that records the verdict v on a document
// that has none: one a federated member sent, which this member has now
// judged (P23 decision 72).
func OfVerdict(v evidenceapi.Verdict) map[string][]string {
	return map[string][]string{Verdict: {verdictOf(v)}}
}

// OfReactivation returns the properties a reactivation sets on the
// document: the verdict of the new upload, and no revocation. The empty
// list removes the property (artifacts/api.EvidenceFiles.SetProperties).
func OfReactivation(v evidenceapi.Verdict) map[string][]string {
	return map[string][]string{Verdict: {verdictOf(v)}, Revocation: {}}
}

// encode is v as JSON. The types it is given hold only text and times,
// which always encode.
func encode(v any) string {
	out, _ := json.Marshal(v) //nolint:errchkjson // strings and times cannot fail to encode
	return string(out)
}

// OfAttachment returns the property of an attachment of evidence about the
// file at subjectPath.
func OfAttachment(subjectPath string) map[string][]string {
	return map[string][]string{Subject: {subjectPath}}
}

// RecordOf returns the evidence that the document at documentPath of
// repository describes itself as, from its digest, size and properties. A
// path that is no document's and a property that is missing or does not
// parse are refused with an error that matches kernel.ErrInvalid.
func RecordOf(
	repository, documentPath, sha256 string, size int64, props map[string][]string,
) (evidenceapi.Evidence, error) {
	e, err := ClaimOf(repository, documentPath, sha256, size, props)
	if err != nil {
		return evidenceapi.Evidence{}, err
	}
	var ver verdict
	if err := decode(props, Verdict, &ver); err != nil {
		return evidenceapi.Evidence{}, fmt.Errorf("%s: %w", documentPath, err)
	}
	e.Verdict = evidenceapi.Verdict{
		Signature: evidenceapi.SignatureResult(ver.Signature), KeyAlias: ver.KeyAlias,
		KeyFingerprint: ver.KeyFingerprint, SignerRule: ver.SignerRule,
		CertificateIssuer: ver.CertificateIssuer, CertificateSubject: ver.CertificateSubject,
		TrustRootDigest: ver.TrustRootDigest, Reason: evidenceapi.Reason(ver.Reason),
	}
	if ver.DecidedAt != nil {
		e.Verdict.DecidedAt = ver.DecidedAt.UTC()
	}
	return e, nil
}

// ClaimOf is RecordOf without the verdict: everything a document says of
// itself, which is all a document a federated member sent has before this
// member judges it. Whoever wrote the properties chose these facts, so they
// are claims, and the caller tests them against the signed statement or a
// record this member already holds. A Verdict property is not read.
func ClaimOf(
	repository, documentPath, sha256 string, size int64, props map[string][]string,
) (evidenceapi.Evidence, error) {
	folder, name := path.Split(documentPath)
	folder = strings.TrimSuffix(folder, "/")
	// .evidence/<A>/<B>/<name>: B is the subject's SHA-256.
	parts := strings.Split(folder, "/")
	if len(parts) != 3 || parts[0] != artifactsapi.EvidenceFolder || name == "" {
		return evidenceapi.Evidence{}, fmt.Errorf("%w: %s is not an evidence document's path", kernel.ErrInvalid, documentPath)
	}
	subject, ok := one(props, Subject)
	if !ok {
		return evidenceapi.Evidence{}, fmt.Errorf("%w: %s has no single %s property", kernel.ErrInvalid, documentPath, Subject)
	}
	var rec record
	if err := decode(props, Record, &rec); err != nil {
		return evidenceapi.Evidence{}, fmt.Errorf("%s: %w", documentPath, err)
	}
	e := evidenceapi.Evidence{
		ID: register.ID(repository, documentPath),
		Subject: evidenceapi.Subject{
			Type: evidenceapi.SubjectType(rec.SubjectType), Repository: repository, Path: subject, SHA256: parts[2],
			Name: rec.SubjectName, Version: rec.SubjectVersion, EntityType: rec.EntityType, EntityID: rec.EntityID,
			Project: rec.Project, Application: rec.Application,
		},
		Name: name, Path: documentPath, SHA256: sha256, Size: size,
		PredicateType: rec.PredicateType, PredicateSlug: rec.PredicateSlug, PredicateCategory: rec.PredicateCategory,
		ProviderID: rec.ProviderID, Stage: rec.Stage, CreatedAt: rec.CreatedAt.UTC(), CreatedBy: rec.CreatedBy,
		Generated: rec.Generated,
	}
	if len(props[Revocation]) > 0 {
		var rev revocation
		if err := decode(props, Revocation, &rev); err != nil {
			return evidenceapi.Evidence{}, fmt.Errorf("%s: %w", documentPath, err)
		}
		if rev.RevokedAt.IsZero() {
			// The zero time is what evidence that was never revoked holds.
			return evidenceapi.Evidence{}, fmt.Errorf("%w: %s: the %s property names no time",
				kernel.ErrInvalid, documentPath, Revocation)
		}
		e.RevokedAt, e.RevokedBy = rev.RevokedAt.UTC(), rev.RevokedBy
	}
	for _, a := range rec.Attachments {
		e.Attachments = append(e.Attachments, evidenceapi.Attachment{
			Name: a.Name, SHA256: a.SHA256, Type: a.Type, Path: path.Join(folder, register.AttachmentsFolder, a.FileName),
		})
	}
	return e, nil
}

// one returns the single value of the property name.
func one(props map[string][]string, name string) (string, bool) {
	values := props[name]
	if len(values) != 1 || values[0] == "" {
		return "", false
	}
	return values[0], true
}

// decode reads the JSON of the property name into v.
func decode(props map[string][]string, name string, v any) error {
	text, ok := one(props, name)
	if !ok {
		return fmt.Errorf("%w: no single %s property", kernel.ErrInvalid, name)
	}
	if err := json.Unmarshal([]byte(text), v); err != nil {
		return fmt.Errorf("%w: the %s property does not parse: %w", kernel.ErrInvalid, name, err)
	}
	return nil
}
