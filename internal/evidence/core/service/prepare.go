package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/authority"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// The subject types of a prepare request, as JFrog's reference lists them.
const (
	prepareArtifact           = "artifact"
	prepareBuild              = "build"
	preparePackage            = "package"
	prepareReleaseBundle      = "release_bundle"
	prepareApplicationVersion = "application_version"
	prepareEntity             = "entity"
)

const (
	// statementType is the in-toto statement version jf writes.
	statementType = "https://in-toto.io/Statement/v1"
	// createdAtLayout is jf's layout for a statement's createdAt (research
	// 46, "Signed document").
	createdAtLayout = "2006-01-02T15:04:05.000Z"
	// subjectRoute is the create route a prepared statement is posted to.
	subjectRoute = "/evidence/api/v1/subject/"
)

var (
	// errSubjectNotFound is 7.x's answer for a build that does not exist,
	// captured (research 46, "Prepare"), and the answer here for a package
	// version that has no lead file the caller may read [I].
	errSubjectNotFound = apierror.New(http.StatusNotFound, "subject not found")
	// errSubjectDigest is 7.x's text for a subject_sha256 that is not the
	// file's. 7.x answers it with 500; a client's mistake is a 400 here
	// (P23 ruling R3, DV-224).
	errSubjectDigest = apierror.New(http.StatusBadRequest, "provided subject_sha256 does not match the file's sha256")
	// P23 ruling R5: subjects of later phases are refused by name.
	errReleaseBundle      = apierror.New(http.StatusBadRequest, "Release bundle subjects are not supported yet (planned for P24)")
	errApplicationVersion = apierror.New(http.StatusBadRequest, "Application version subjects are not supported yet (planned for P25)")
	// errEntity refuses an entity subject until the entity routes exist [I].
	errEntity = apierror.New(http.StatusBadRequest, "Entity subjects are not supported yet")
	// errBuildTimestamp refuses a build_timestamp that is not digits [I].
	errBuildTimestamp = apierror.New(http.StatusBadRequest, "build_timestamp is not a number of seconds or milliseconds")
)

// PrepareAttachment names a stored file to attach to the evidence.
type PrepareAttachment struct {
	Repository, Path string
	// SHA256 may be empty in a request; an answer carries the file's.
	SHA256 string
}

// PrepareRequest asks for the statement of evidence about a subject. The
// members are the request body's, by their JSON names.
type PrepareRequest struct {
	// SubjectType selects the members that name the subject: RepoPath for
	// an artifact; the three Package members; BuildName, BuildNumber and
	// the optional BuildTimestamp and ProjectKey for a build.
	SubjectType string
	// SubjectSHA256, when given, must be the subject file's.
	SubjectSHA256 string
	RepoPath      string

	PackageRepo, PackageName, PackageVersion string

	BuildName, BuildNumber, BuildTimestamp, ProjectKey string

	PredicateType string
	// Predicate is the request's predicate as sent; nil when absent.
	Predicate   json.RawMessage
	Markdown    string
	ProviderID  string
	Attachments []PrepareAttachment
}

// Prepared is a statement to sign and where to post the signed envelope.
type Prepared struct {
	// PostURL is root-relative: the create route of the file the statement
	// is about.
	PostURL string
	// Payload is the statement's bytes, the envelope's payload.
	Payload []byte
	// Attachments repeats the request's, each with its SHA-256.
	Attachments []PrepareAttachment
}

// validator is one line of the Go validator library JFrog's service
// answers a malformed request with, captured for an unknown subject_type
// (research 46, "Prepare"). field is the path below the request struct.
func validator(field, tag string) string {
	last := field[strings.LastIndex(field, ".")+1:]
	return "Key: 'IntotoStatementGenerateRequest." + field + "' Error:Field validation for '" + last +
		"' failed on the '" + tag + "' tag"
}

// validate returns the 400 for a request that lacks a member its subject
// type needs, one validator line for each, in the order of JFrog's
// reference; nil when none is missing.
func (r PrepareRequest) validate() error {
	var lines []string
	need := func(value, field, tag string) {
		if value == "" {
			lines = append(lines, validator(field, tag))
		}
	}
	// JSON's null is an absent predicate, as Go's decoder reads it.
	if len(r.Predicate) == 0 || string(r.Predicate) == "null" {
		lines = append(lines, validator("Predicate", "required"))
	}
	need(r.PredicateType, "PredicateType", "required")
	switch r.SubjectType {
	case "":
		lines = append(lines, validator("Subject.SubjectType", "required"))
	case prepareArtifact:
		need(r.RepoPath, "Subject.RepoPath", "required_if")
	case prepareBuild:
		need(r.BuildName, "Subject.BuildName", "required_if")
		need(r.BuildNumber, "Subject.BuildNumber", "required_if")
	case preparePackage:
		need(r.PackageRepo, "Subject.PackageRepo", "required_if")
		need(r.PackageName, "Subject.PackageName", "required_if")
		need(r.PackageVersion, "Subject.PackageVersion", "required_if")
	case prepareReleaseBundle, prepareApplicationVersion, prepareEntity:
	default:
		lines = append(lines, validator("Subject.SubjectType", "oneof"))
	}
	if len(lines) == 0 {
		return nil
	}
	return apierror.New(http.StatusBadRequest, strings.Join(lines, "\n"))
}

// Prepare builds the statement a client signs to create evidence about an
// artifact, a package version or a build, and names the route to post the
// signed envelope to. It writes nothing.
//
// The subject is always a stored file: the artifact itself, the package
// version's lead file, or the build run's document. The caller needs Read
// on it, in the build section for a build's document, and a file the
// caller may not read is answered exactly as one that does not exist.
// Annotate is not asked [I]: the create that follows asks it.
func (s *Service) Prepare(ctx context.Context, req PrepareRequest) (Prepared, error) {
	p, ok := kernel.FromContext(ctx)
	if !ok {
		return Prepared{}, kernel.ErrUnauthenticated
	}
	if err := req.validate(); err != nil {
		return Prepared{}, err
	}
	switch req.SubjectType {
	case prepareReleaseBundle:
		return Prepared{}, errReleaseBundle
	case prepareApplicationVersion:
		return Prepared{}, errApplicationVersion
	case prepareEntity:
		return Prepared{}, errEntity
	}
	if len(req.Attachments) > 1 {
		return Prepared{}, badRequestf("the request has more than one attachment")
	}
	subject, err := s.prepareSubject(ctx, req)
	if err != nil {
		return Prepared{}, err
	}
	if req.SubjectSHA256 != "" && !strings.EqualFold(req.SubjectSHA256, subject.SHA256) {
		return Prepared{}, errSubjectDigest
	}
	st := attest.Statement{
		Type:          statementType,
		Subject:       []attest.ResourceDescriptor{{Digest: map[string]string{"sha256": subject.SHA256}}},
		PredicateType: req.PredicateType, Predicate: req.Predicate,
		CreatedAt: s.now().Format(createdAtLayout), CreatedBy: p.Name, Markdown: req.Markdown,
	}
	out := Prepared{PostURL: postURL(subject, req.ProviderID)}
	for _, in := range req.Attachments {
		// One answer for a file that does not exist, one the caller may
		// not read and one with another digest: a refusal that told them
		// apart would give the digest of a file the caller cannot read.
		file, ok := s.readable(ctx, in.Repository, in.Path)
		if !ok || in.SHA256 != "" && !strings.EqualFold(file.SHA256, in.SHA256) {
			return Prepared{}, errAttachment
		}
		st.Attachments = append(st.Attachments, attest.AttachmentRef{Name: path.Base(file.Path), SHA256: file.SHA256})
		out.Attachments = append(out.Attachments, PrepareAttachment{Repository: in.Repository, Path: in.Path, SHA256: file.SHA256})
	}
	// Without HTML escaping: the predicate and the Markdown are written
	// as the client sent them. A predicate that is not JSON fails here.
	var payload bytes.Buffer
	enc := json.NewEncoder(&payload)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(st); err != nil {
		return Prepared{}, badRequestf("the predicate is not a JSON object")
	}
	// Encode ends the value with a line feed.
	out.Payload = bytes.TrimSuffix(payload.Bytes(), []byte("\n"))
	// What is returned must be accepted by the create once it is signed,
	// so the create's own reading of a statement decides here too: a
	// predicate that is no object, a predicate type that is not ASCII.
	if _, err := attest.ParseStatement(out.Payload); err != nil {
		return Prepared{}, refused(err)
	}
	return out, nil
}

// postURL is the create route of the subject, each segment of its path
// escaped: a build's document has a % of its own in its name.
func postURL(subject artifactsapi.EvidenceSubject, providerID string) string {
	segments := strings.Split(subject.Repository+"/"+subject.Path, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	target := subjectRoute + strings.Join(segments, "/")
	if providerID != "" {
		// The create reads the provider from its query [I]: nothing else
		// would carry the request's provider_id to it.
		target += "?providerId=" + url.QueryEscape(providerID)
	}
	return target
}

// prepareSubject finds the file the request's subject stands for and
// checks the caller's Read on it.
func (s *Service) prepareSubject(ctx context.Context, req PrepareRequest) (artifactsapi.EvidenceSubject, error) {
	var (
		subject artifactsapi.EvidenceSubject
		err     error
		// missing is the answer for a subject that does not exist, and so
		// for one the caller may not read.
		missing error = errSubjectNotFound
	)
	switch req.SubjectType {
	case prepareArtifact:
		key, p, _ := strings.Cut(strings.Trim(req.RepoPath, "/"), "/")
		p = trimPath(p)
		// 7.x's text, captured, with the path as the client wrote it.
		missing = fileNotFound(key, p)
		if p == "" {
			return subject, missing
		}
		subject, err = s.Files.Locate(ctx, key, p)
	case preparePackage:
		if s.Leads == nil {
			return subject, apierror.ErrNotImplemented
		}
		var lead artifactsapi.LeadFile
		lead, err = s.Leads.LeadFile(ctx, req.PackageRepo, req.PackageName, req.PackageVersion)
		if errors.Is(err, artifactsapi.ErrNoLeadFile) {
			return subject, missing
		}
		if err == nil {
			// A lead in a remote repository's cache is refused here as
			// kernel.ErrInvalid: no evidence can be attached to it.
			subject, err = s.Files.Subject(ctx, lead.Repository, lead.Path)
		}
	default:
		if s.Builds == nil {
			return subject, apierror.ErrNotImplemented
		}
		subject, err = s.Builds.BuildSubject(ctx, req.ProjectKey, req.BuildName, req.BuildNumber, req.BuildTimestamp)
		if errors.Is(err, kernel.ErrInvalid) {
			return subject, errBuildTimestamp
		}
	}
	switch {
	// Not a file evidence can be about (a folder, an evidence file, a file
	// of a remote repository) is no subject either [I], and answering it
	// apart would tell a caller without Read what the path holds.
	case errors.Is(err, kernel.ErrNotFound), errors.Is(err, kernel.ErrInvalid):
		return subject, missing
	case err != nil:
		return subject, fmt.Errorf("evidence subject of a %s: %w", req.SubjectType, err)
	}
	c, err := s.Repositories.Get(ctx, subject.Repository)
	if err != nil {
		return subject, fmt.Errorf("evidence repository %s: %w", subject.Repository, err)
	}
	if !s.allow(ctx, targetOf(c), subject.Path, authority.Read) {
		return subject, missing
	}
	return subject, nil
}
