package bundlev2

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// The fixed texts of a version's statement and envelope (research 47, "What
// a version is").
const (
	StatementType = "https://in-toto.io/Statement/v1"
	PredicateType = "https://jfrog.com/evidence/release-bundle/v1"
	// PayloadType is the envelope's payloadType, and part of what is signed.
	PayloadType = "application/vnd.in-toto+json"
	// RoleStandalone is the one artifactRole captured.
	RoleStandalone = "STANDALONE"

	originRLM = "RLM"
	// timestampLayout is the predicate's timestamp: UTC, milliseconds, "Z".
	timestampLayout = "2006-01-02T15:04:05.000Z"
	// buildStartedLayout is how a build-info document writes "started".
	buildStartedLayout = "2006-01-02T15:04:05.000-0700"
	// documentsFolder holds, below a version's folder, the build-info
	// documents of its build sources.
	documentsFolder = "builds"
)

// The source types as the statement spells them.
const (
	SourceArtifacts      = "ARTIFACTS"
	SourceAQL            = "AQL"
	SourceBuilds         = "BUILDS"
	SourceReleaseBundles = "RELEASE_BUNDLES"
	SourcePackages       = "PACKAGES"
)

// Statement is the in-toto statement of a version: what its envelope signs.
// Field order is the wire order, which Encode keeps, so two instances
// produce equal bytes for equal input.
type Statement struct {
	Type          string    `json:"_type"` //nolint:tagliatelle // the name in the signed statement
	Subject       []Subject `json:"subject"`
	PredicateType string    `json:"predicateType"` //nolint:tagliatelle // the name in the signed statement
	Predicate     Predicate `json:"predicate"`
}

// Subject is one file of the version.
type Subject struct {
	// URI is "artifacts/<package type>/<path>".
	URI         string      `json:"uri"`
	Digest      Digest      `json:"digest"`
	Annotations Annotations `json:"annotations"`
}

// Digest is a subject's content.
type Digest struct {
	SHA256 string `json:"sha256"`
}

// Annotations describe a subject beyond its content.
type Annotations struct {
	Size          int64  `json:"size"`
	PackageType   string `json:"packageType"`   //nolint:tagliatelle // the name in the signed statement
	SourceRepoKey string `json:"sourceRepoKey"` //nolint:tagliatelle // the name in the signed statement
	ArtifactRole  string `json:"artifactRole"`  //nolint:tagliatelle // the name in the signed statement
	// Properties is [] when the file has none.
	Properties []SubjectProperty `json:"properties"`
}

// SubjectProperty is one property of a subject with its values.
type SubjectProperty struct {
	Key    string   `json:"key"`
	Values []string `json:"values"`
}

// Predicate says who made the version, when, and from what.
type Predicate struct {
	// Timestamp is the version's creation time: UTC, milliseconds, "Z".
	Timestamp string   `json:"timestamp"`
	CreatedBy string   `json:"createdBy"` //nolint:tagliatelle // the name in the signed statement
	ServiceID string   `json:"serviceId"` //nolint:tagliatelle // the name in the signed statement
	Origin    string   `json:"origin"`
	Draft     bool     `json:"draft"`
	Sources   []Source `json:"sources"`
	Filters   Filters  `json:"filters"`
}

// Source is one entry of the predicate's sources. Exactly one of the lists
// is set, by Type.
type Source struct {
	// ID is the sourceId, from 1.
	ID   int
	Type string
	// Artifacts are "<repository>/<path>".
	Artifacts      []string
	AQL            string
	Builds         []SourceBuild
	ReleaseBundles []SourceBundle
	Packages       []SourcePackage
}

// SourceBuild is one build of a BUILDS source. Repository is the build-info
// repository the run was read from and SHA256 its document's.
type SourceBuild struct {
	Name, Number, Repository, SHA256 string
	Started                          time.Time
}

// SourceBundle is one release bundle version of a RELEASE_BUNDLES source.
type SourceBundle struct{ Name, Version, RepositoryKey string }

// SourcePackage is one package version of a PACKAGES source.
type SourcePackage struct{ Name, Version, Type, RepositoryKey string }

// Filter is one condition of a request's filters, with the member names of
// the request. A member the request did not send is nil and is not written;
// one it sent as "" is written as "", as captured, and matches anything.
type Filter struct {
	PackageType    *string `json:"package_type,omitempty"`
	PackageName    *string `json:"package_name,omitempty"`
	PackageVersion *string `json:"package_version,omitempty"`
	Path           *string `json:"path,omitempty"`
	SHA256         *string `json:"sha256,omitempty"`
}

// Filters are the predicate's filters: the conditions of the create and of
// every update that added a file, as they were sent. Each list is [] when
// it has none, never null.
type Filters struct {
	Included []Filter `json:"included"`
	Excluded []Filter `json:"excluded"`
}

// Empty reports whether the filters hold no condition, and so keep every
// file.
func (f Filters) Empty() bool { return len(f.Included) == 0 && len(f.Excluded) == 0 }

// sourceWire is a source as it is written. Each list is a pointer so that
// the one its type has is written even when empty, and the others not at
// all; the members stand in the order they are written in.
type sourceWire struct {
	ID             int            `json:"sourceId"`   //nolint:tagliatelle // the name in the signed statement
	Type           string         `json:"sourceType"` //nolint:tagliatelle // the name in the signed statement
	Artifacts      *[]artifactRef `json:"artifacts,omitempty"`
	AQL            *string        `json:"aql,omitempty"`
	Builds         *[]buildRef    `json:"builds,omitempty"`
	ReleaseBundles *[]bundleRef   `json:"releaseBundles,omitempty"` //nolint:tagliatelle // the name in the signed statement
	Packages       *[]packageRef  `json:"packages,omitempty"`
	// Upstream is always empty: no captured source named another.
	Upstream []int `json:"upstreamSourceIds"` //nolint:tagliatelle // the name in the signed statement
}

type artifactRef struct {
	Path string `json:"path"`
}

type buildRef struct {
	Name       string `json:"buildName"`       //nolint:tagliatelle // the name in the signed statement
	Number     string `json:"buildNumber"`     //nolint:tagliatelle // the name in the signed statement
	Repository string `json:"buildRepository"` //nolint:tagliatelle // the name in the signed statement
	Started    string `json:"buildStarted"`    //nolint:tagliatelle // the name in the signed statement
	SHA256     string `json:"sha256"`
}

type bundleRef struct {
	Name          string `json:"releaseBundleName"`    //nolint:tagliatelle // the name in the signed statement
	Version       string `json:"releaseBundleVersion"` //nolint:tagliatelle // the name in the signed statement
	RepositoryKey string `json:"repositoryKey"`        //nolint:tagliatelle // the name in the signed statement
}

type packageRef struct {
	Name          string `json:"packageName"`    //nolint:tagliatelle // the name in the signed statement
	Version       string `json:"packageVersion"` //nolint:tagliatelle // the name in the signed statement
	Type          string `json:"packageType"`    //nolint:tagliatelle // the name in the signed statement
	RepositoryKey string `json:"repositoryKey"`  //nolint:tagliatelle // the name in the signed statement
}

// MarshalJSON writes sourceId, sourceType, the one list the type has, then
// upstreamSourceIds. A type that is none of the five is an error: a
// statement with a source nobody can read back must not be signed.
func (s Source) MarshalJSON() ([]byte, error) {
	w := sourceWire{ID: s.ID, Type: s.Type, Upstream: []int{}}
	switch s.Type {
	case SourceArtifacts:
		list := make([]artifactRef, 0, len(s.Artifacts))
		for _, p := range s.Artifacts {
			list = append(list, artifactRef{Path: p})
		}
		w.Artifacts = &list
	case SourceAQL:
		w.AQL = &s.AQL
	case SourceBuilds:
		list := make([]buildRef, 0, len(s.Builds))
		for _, b := range s.Builds {
			list = append(list, buildRef{
				Name: b.Name, Number: b.Number, Repository: b.Repository,
				Started: b.Started.UTC().Format(buildStartedLayout), SHA256: b.SHA256,
			})
		}
		w.Builds = &list
	case SourceReleaseBundles:
		list := make([]bundleRef, 0, len(s.ReleaseBundles))
		for _, b := range s.ReleaseBundles {
			list = append(list, bundleRef(b))
		}
		w.ReleaseBundles = &list
	case SourcePackages:
		list := make([]packageRef, 0, len(s.Packages))
		for _, p := range s.Packages {
			list = append(list, packageRef(p))
		}
		w.Packages = &list
	default:
		return nil, fmt.Errorf("release bundle source type %q: %w", s.Type, kernel.ErrInvalid)
	}
	return encode(w)
}

// UnmarshalJSON reads what MarshalJSON writes. The list of the source's
// type is set, empty when the document gives none, and no other.
func (s *Source) UnmarshalJSON(data []byte) error {
	var w sourceWire
	if err := json.Unmarshal(data, &w); err != nil {
		return fmt.Errorf("release bundle source: %w", err)
	}
	out := Source{ID: w.ID, Type: w.Type}
	switch w.Type {
	case SourceArtifacts:
		out.Artifacts = []string{}
		for _, a := range deref(w.Artifacts) {
			out.Artifacts = append(out.Artifacts, a.Path)
		}
	case SourceAQL:
		if w.AQL != nil {
			out.AQL = *w.AQL
		}
	case SourceBuilds:
		out.Builds = []SourceBuild{}
		for _, b := range deref(w.Builds) {
			started, err := time.Parse(buildStartedLayout, b.Started)
			if err != nil {
				return fmt.Errorf("release bundle source build %s/%s: buildStarted: %w", b.Name, b.Number, kernel.ErrInvalid)
			}
			out.Builds = append(out.Builds, SourceBuild{
				Name: b.Name, Number: b.Number, Repository: b.Repository, SHA256: b.SHA256, Started: started.UTC(),
			})
		}
	case SourceReleaseBundles:
		out.ReleaseBundles = []SourceBundle{}
		for _, b := range deref(w.ReleaseBundles) {
			out.ReleaseBundles = append(out.ReleaseBundles, SourceBundle(b))
		}
	case SourcePackages:
		out.Packages = []SourcePackage{}
		for _, p := range deref(w.Packages) {
			out.Packages = append(out.Packages, SourcePackage(p))
		}
	default:
		return fmt.Errorf("release bundle source type %q: %w", w.Type, kernel.ErrInvalid)
	}
	*s = out
	return nil
}

func deref[T any](list *[]T) []T {
	if list == nil {
		return nil
	}
	return *list
}

// NewStatement builds the statement of the version v from its files in
// subject order, its sources and its filters. A file's properties are
// written ordered by key, and a list that is empty is written as [], so the
// bytes depend on the content alone.
func NewStatement(v model.Version, files []model.VersionFile, sources []Source, filters Filters) Statement {
	subjects := make([]Subject, 0, len(files))
	for _, f := range files {
		role := f.Role
		if role == "" {
			role = RoleStandalone
		}
		subjects = append(subjects, Subject{
			URI:    f.SubjectURI(),
			Digest: Digest{SHA256: f.SHA256},
			Annotations: Annotations{
				Size: f.Size, PackageType: f.PackageType, SourceRepoKey: f.SourceRepository,
				ArtifactRole: role, Properties: subjectProperties(f.Properties),
			},
		})
	}
	return Statement{
		Type: StatementType, Subject: subjects, PredicateType: PredicateType,
		Predicate: Predicate{
			Timestamp: v.Created.UTC().Format(timestampLayout),
			CreatedBy: v.CreatedBy, ServiceID: v.ServiceID, Origin: originRLM, Draft: v.Draft(),
			Sources: append([]Source{}, sources...),
			Filters: Filters{
				Included: append([]Filter{}, filters.Included...),
				Excluded: append([]Filter{}, filters.Excluded...),
			},
		},
	}
}

func subjectProperties(props []model.Property) []SubjectProperty {
	out := make([]SubjectProperty, 0, len(props))
	for _, p := range props {
		out = append(out, SubjectProperty{Key: p.Key, Values: append([]string{}, p.Values...)})
	}
	// Stable, so two values lists of one key keep the order they came in.
	slices.SortStableFunc(out, func(a, b SubjectProperty) int { return strings.Compare(a.Key, b.Key) })
	return out
}

// Encode returns the statement as compact JSON with its members in the
// captured order: the bytes an envelope carries and a signature covers.
func (st Statement) Encode() ([]byte, error) {
	return encode(st)
}

// encode is json.Marshal without the escaping of <, > and &, which the
// captured statement does not have: an AQL source holds its query as sent.
func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("encode the release bundle statement: %w", err)
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// ParseStatement reads a statement back from an envelope's payload. A
// payload that is not a release bundle statement matches kernel.ErrInvalid.
func ParseStatement(payload []byte) (Statement, error) {
	var st Statement
	if err := json.Unmarshal(payload, &st); err != nil {
		return Statement{}, fmt.Errorf("release bundle statement: %w: %w", kernel.ErrInvalid, err)
	}
	if st.Type != StatementType || st.PredicateType != PredicateType {
		return Statement{}, fmt.Errorf("release bundle statement of type %q with predicate %q: %w",
			st.Type, st.PredicateType, kernel.ErrInvalid)
	}
	return st, nil
}

// Document is a build-info document a version keeps: its path below the
// version's folder and its content.
type Document struct{ Path, SHA256 string }

// Documents returns the build-info documents the BUILDS sources name, each
// at builds/<build repository>/<name>/<number>-<started millis>.json with
// the segments encoded as the build-info repository stores them. The
// statement is the only durable list of these files.
func (st Statement) Documents() []Document {
	var docs []Document
	for _, s := range st.Predicate.Sources {
		for _, b := range s.Builds {
			docs = append(docs, Document{
				Path:   documentsFolder + "/" + b.Repository + "/" + artifactsapi.BuildDocumentPath(b.Name, b.Number, b.Started),
				SHA256: b.SHA256,
			})
		}
	}
	return docs
}
