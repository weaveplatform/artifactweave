package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"regexp"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// The manifest media types the registry stores (decision 0031).
const (
	MediaTypeOCIManifest    = "application/vnd.oci.image.manifest.v1+json"
	MediaTypeOCIIndex       = "application/vnd.oci.image.index.v1+json"
	MediaTypeDockerManifest = "application/vnd.docker.distribution.manifest.v2+json"
	MediaTypeDockerList     = "application/vnd.docker.distribution.manifest.list.v2+json"
)

// The image configurations whose platform and labels become properties.
// Another config type is an artifact's (a signature, a Helm chart) and
// carries neither.
const (
	mediaTypeOCIConfig    = "application/vnd.oci.image.config.v1+json"
	mediaTypeDockerConfig = "application/vnd.docker.container.image.v1+json"
)

// MaxManifestSize is the largest manifest accepted: the specification asks
// registries to take at least 4 MB, and a larger one answers 413.
const MaxManifestSize = 4 << 20

// maxConfigSize bounds how much of a config blob is read for its properties.
// A config is a few kilobytes; one larger than a manifest may be is not read.
const maxConfigSize = MaxManifestSize

// The stored manifest's file name in its tag or digest folder, which jf
// reads (research 23, 5.1).
const (
	ManifestFile     = "manifest.json"
	ListManifestFile = "list.manifest.json"
)

// The properties set on every stored manifest (decision 0031). jf finds a
// manifest by digest through ManifestDigestProperty and SHA256Property, and
// Docker clients pulling through Artifactory fail with "missing signature
// key" when one is wrong (research 23, 5.2).
const (
	ManifestProperty       = "docker.manifest"
	ManifestDigestProperty = "docker.manifest.digest"
	ManifestTypeProperty   = "docker.manifest.type"
	RepoNameProperty       = "docker.repoName"
	SHA256Property         = "sha256"
	// LabelPropertyPrefix starts the property of each label of an image's
	// config.
	LabelPropertyPrefix = "docker.label."
	// OSProperty and ArchitectureProperty are an image's platform, from its
	// config, as Artifactory sets them on manifest.json from 7.125.4.
	OSProperty           = "docker.os"
	ArchitectureProperty = "docker.architecture"
)

// ContentTypeProperty is the type a file downloads with on the item route
// (7.x's CONTENT_TYPE_PROP_KEY), which a pushed manifest carries
// (PushProperties).
const ContentTypeProperty = "artifactory.content-type"

// The properties a pushed image manifest is found by type with
// (PushProperties). OCIArtifactTypeProperty is JFrog's name, not to be
// mistaken for ArtifactTypeProperty, oci.artifactType, from which this
// registry answers the referrers API.
const (
	ConfigTypeProperty      = "docker.config.media.type"
	OCIArtifactTypeProperty = "oci.artifact.type"
)

// HeldPlatformProperty marks, as "true", the manifest in a digest folder
// that the registry wrote itself to keep a platform a list names, where a
// client pushed it by tag alone. Such a folder goes with the last tag that
// holds the manifest once no list names it; without the mark it would look
// like one a client pushed by digest, which stays. JFrog has no such
// property: how it tells the two apart is not visible [I].
const HeldPlatformProperty = "artifactweave.docker.platform"

// ErrManifestInvalid is a manifest the registry refuses to store:
// MANIFEST_INVALID.
var ErrManifestInvalid = errors.New("docker: invalid manifest")

// Descriptor points at a blob or a manifest from a manifest.
//
//nolint:tagliatelle // the OCI image specification's field names
type Descriptor struct {
	MediaType    string            `json:"mediaType"`
	Digest       string            `json:"digest"`
	Size         int64             `json:"size"`
	ArtifactType string            `json:"artifactType,omitempty"`
	Annotations  map[string]string `json:"annotations,omitempty"`
	URLs         []string          `json:"urls,omitempty"`
	// Platform is the platform an index's entry names; nil when it names
	// none, as on every descriptor outside an index.
	Platform *Platform `json:"platform,omitempty"`
}

// Platform is the platform an index's entry runs on. buildx names an
// attestation manifest's platform unknown/unknown.
//
//nolint:tagliatelle // the OCI image specification's field names
type Platform struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
	Variant      string `json:"variant,omitempty"`
}

// Manifest is a parsed image manifest, image index or Docker manifest list.
type Manifest struct {
	// MediaType is the type the manifest is stored as: the Content-Type it
	// was pushed with.
	MediaType string
	// Digest is the SHA-256 of the exact bytes pushed, in hex.
	Digest string
	// Config and Layers are an image manifest's blobs.
	Config *Descriptor
	Layers []Descriptor
	// Manifests are an index's children.
	Manifests []Descriptor
	// Subject is the manifest this one refers to, if any.
	Subject *Descriptor
	// ArtifactType and Annotations are the manifest's own, which the
	// referrers API reports for it.
	ArtifactType string
	Annotations  map[string]string
}

// wire is a manifest's JSON as all four types spell it.
//
//nolint:tagliatelle // the OCI image specification's field names
type wire struct {
	SchemaVersion *int              `json:"schemaVersion"`
	MediaType     string            `json:"mediaType"`
	ArtifactType  string            `json:"artifactType"`
	Config        *Descriptor       `json:"config"`
	Layers        []Descriptor      `json:"layers"`
	Manifests     []Descriptor      `json:"manifests"`
	Subject       *Descriptor       `json:"subject"`
	Annotations   map[string]string `json:"annotations"`
}

// IsIndex reports whether the manifest is an image index or manifest list.
func (m Manifest) IsIndex() bool {
	return m.MediaType == MediaTypeOCIIndex || m.MediaType == MediaTypeDockerList
}

// File is the name the manifest is stored under in its folder.
func (m Manifest) File() string {
	if m.IsIndex() {
		return ListManifestFile
	}
	return ManifestFile
}

// Blobs are the digests of the blobs that must be in the image before an
// image manifest is stored: its config and its layers, once each, in the
// manifest's order. Non-distributable and foreign layers live elsewhere by
// design and are not required (decision 0031).
func (m Manifest) Blobs() []string {
	var out []string
	seen := map[string]bool{}
	for _, d := range m.BlobDescriptors() {
		if !seen[d.Digest] {
			seen[d.Digest] = true
			out = append(out, d.Digest)
		}
	}
	return out
}

// BlobDescriptors are the descriptors behind Blobs: the config and every
// layer the registry must hold, in order and with any repeats, so that each
// descriptor's size can be checked against the stored content.
func (m Manifest) BlobDescriptors() []Descriptor {
	var out []Descriptor
	if m.Config != nil {
		out = append(out, *m.Config)
	}
	for _, l := range m.Layers {
		if !elsewhere(l.MediaType) {
			out = append(out, l)
		}
	}
	return out
}

// elsewhere reports whether a layer of media type t is one an image may
// reference without the registry holding it.
func elsewhere(t string) bool {
	return strings.HasPrefix(t, "application/vnd.oci.image.layer.nondistributable.") ||
		t == "application/vnd.docker.image.rootfs.foreign.diff.tar.gzip"
}

// ParseManifest parses body, pushed with contentType, as the manifest whose
// SHA-256 is hex. It refuses with ErrManifestInvalid a schema-1 manifest
// (DV-034), any type but the four stored, a body that does not parse, a
// mediaType field that disagrees with contentType, and descriptors without
// a valid digest. Without a Content-Type the body's own mediaType names
// the type.
func ParseManifest(contentType string, body []byte, hex string) (Manifest, error) {
	t := ""
	if contentType != "" {
		parsed, _, err := mime.ParseMediaType(contentType)
		if err != nil {
			return Manifest{}, fmt.Errorf("%w: Content-Type %q does not parse",
				ErrManifestInvalid, contentType)
		}
		t = parsed
	}
	var w wire
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&w); err != nil || dec.More() {
		return Manifest{}, fmt.Errorf("%w: the body is not a json manifest", ErrManifestInvalid)
	}
	if t == "" {
		t = w.MediaType
	}
	switch t {
	case MediaTypeOCIManifest, MediaTypeOCIIndex, MediaTypeDockerManifest, MediaTypeDockerList:
	case "application/vnd.docker.distribution.manifest.v1+json",
		"application/vnd.docker.distribution.manifest.v1+prettyjws":
		return Manifest{}, fmt.Errorf(
			"%w: schema 1 manifests are not accepted; push the image with a current client",
			ErrManifestInvalid)
	default:
		return Manifest{}, fmt.Errorf("%w: unsupported manifest media type %q",
			ErrManifestInvalid, t)
	}
	if w.MediaType != "" && w.MediaType != t {
		return Manifest{}, fmt.Errorf("%w: mediaType %q does not match Content-Type %q",
			ErrManifestInvalid, w.MediaType, t)
	}
	if w.SchemaVersion == nil || *w.SchemaVersion != 2 {
		return Manifest{}, fmt.Errorf("%w: schemaVersion must be 2", ErrManifestInvalid)
	}
	m := Manifest{
		MediaType: t, Digest: hex, Config: w.Config, Layers: w.Layers,
		Manifests: w.Manifests, Subject: w.Subject,
		ArtifactType: w.ArtifactType, Annotations: w.Annotations,
	}
	if !m.IsIndex() && m.Config == nil {
		return Manifest{}, fmt.Errorf("%w: an image manifest needs a config", ErrManifestInvalid)
	}
	if m.IsIndex() && (m.Config != nil || len(m.Layers) > 0) {
		return Manifest{}, fmt.Errorf("%w: an index has no config or layers", ErrManifestInvalid)
	}
	for _, d := range m.descriptors() {
		if !ValidDigest(d.Digest) {
			return Manifest{}, fmt.Errorf("%w: invalid descriptor digest %q",
				ErrManifestInvalid, d.Digest)
		}
	}
	return m, nil
}

func (m Manifest) descriptors() []Descriptor {
	var out []Descriptor
	if m.Config != nil {
		out = append(out, *m.Config)
	}
	out = append(out, m.Layers...)
	out = append(out, m.Manifests...)
	if m.Subject != nil {
		out = append(out, *m.Subject)
	}
	return out
}

// ConfigType is the media type of an image manifest's config, "" for an
// index.
func (m Manifest) ConfigType() string {
	if m.Config == nil {
		return ""
	}
	return m.Config.MediaType
}

// Properties are the properties of the manifest stored in folder of the
// image name: the five jf and Docker clients rely on, oci.subject and
// oci.artifactType for a manifest with a subject, which the referrers API
// is answered from (DV-036), the image's docker.os and docker.architecture,
// and a docker.label.<label> for each of its labels. A label whose name no
// property key may carry is left out.
func Properties(m Manifest, name, folder string, c Config) model.Properties {
	p := model.Properties{}
	p.Set(ManifestProperty, folder)
	p.Set(ManifestDigestProperty, "sha256:"+m.Digest)
	p.Set(ManifestTypeProperty, m.MediaType)
	p.Set(RepoNameProperty, name)
	p.Set(SHA256Property, m.Digest)
	if m.Subject != nil {
		p.Set(SubjectProperty, m.Subject.Digest)
		if t := m.ReferrerType(); t != "" {
			p.Set(ArtifactTypeProperty, t)
		}
	}
	// An empty value would make a search for the platform match an image
	// that never named one.
	if c.OS != "" {
		p.Set(OSProperty, c.OS)
	}
	if c.Architecture != "" {
		p.Set(ArchitectureProperty, c.Architecture)
	}
	for k, v := range c.Labels {
		key := LabelPropertyPrefix + k
		if model.ValidatePropertyKey(key) == nil {
			p.Set(key, v)
		}
	}
	return p
}

// PushProperties are the Properties of a manifest a client pushes to a
// local repository, with the ones JFrog 7.184.0 also writes on a push, as
// captured: ContentTypeProperty on manifest.json and list.manifest.json
// alike, and on an image manifest ConfigTypeProperty and
// OCIArtifactTypeProperty. ContentTypeProperty is the manifest's media type;
// for a list that value is taken from the image's case [I]. So the item route
// serves a pushed manifest with its media type; the registry answers with the
// pushed type whatever the property says (getManifest). No source shows any
// of the three on a remote repository's cached manifest, so that carries
// none [I].
//
// OCIArtifactTypeProperty is the config's media type, as captured for a
// plain image, or the manifest's own artifactType when it gives one [I]. A
// manifest with a subject gets none: what JFrog writes there was not read,
// and ArtifactTypeProperty, which answers the referrers API, holds its type.
func PushProperties(m Manifest, name, folder string, c Config) model.Properties {
	p := Properties(m, name, folder, c)
	p.Set(ContentTypeProperty, m.MediaType)
	if m.IsIndex() {
		return p
	}
	artifact := m.ArtifactType
	if m.Config != nil && m.Config.MediaType != "" {
		p.Set(ConfigTypeProperty, m.Config.MediaType)
		if artifact == "" {
			artifact = m.Config.MediaType
		}
	}
	if m.Subject == nil && artifact != "" {
		p.Set(OCIArtifactTypeProperty, artifact)
	}
	return p
}

// Config is what an image's config gives its manifest's properties.
type Config struct {
	// OS and Architecture are the config's own fields. A platform variant
	// (arm's v7, arm64's v8) is not part of either: Artifactory documents
	// no variant property, so docker.architecture holds the config's
	// architecture exactly as an index's platform names it, recorded as
	// [I] on #216 (decision 0031).
	OS           string
	Architecture string
	Labels       map[string]string
}

// ReadConfig reads an image config of media type configType from r. A
// config of another type, an artifact's, or one too large or malformed to
// read gives nothing: this is metadata, and a push never fails for it.
func ReadConfig(configType string, r io.Reader) Config {
	if configType != mediaTypeOCIConfig && configType != mediaTypeDockerConfig {
		return Config{}
	}
	raw, err := io.ReadAll(io.LimitReader(r, maxConfigSize+1))
	if err != nil || len(raw) > maxConfigSize {
		return Config{}
	}
	var c struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
		Config       struct {
			Labels map[string]string `json:"Labels"` //nolint:tagliatelle // Docker's config names it so
		} `json:"config"`
	}
	if json.Unmarshal(raw, &c) != nil {
		return Config{}
	}
	return Config{OS: c.OS, Architecture: c.Architecture, Labels: c.Config.Labels}
}

// digestRE is the specification's digest grammar: an algorithm and its
// encoded value.
var (
	digestRE = regexp.MustCompile(`^[a-z0-9]+(?:[+._-][a-z0-9]+)*:[a-zA-Z0-9=_-]+$`)
	hexRE    = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

// ValidDigest reports whether d is a digest by the specification's
// grammar; a sha256 digest must also be 64 lower-case hex characters.
func ValidDigest(d string) bool {
	if !digestRE.MatchString(d) {
		return false
	}
	alg, enc, _ := strings.Cut(d, ":")
	return alg != "sha256" || hexRE.MatchString(enc)
}

// SHA256Hex returns the hex of a valid sha256 digest; ok is false for
// another algorithm or an invalid digest.
func SHA256Hex(d string) (hex string, ok bool) {
	enc, found := strings.CutPrefix(d, "sha256:")
	if !found || !hexRE.MatchString(enc) {
		return "", false
	}
	return enc, true
}

// tagRE is the specification's tag grammar.
var tagRE = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9._-]{0,127}$`)

// ValidTag reports whether tag is a tag by the specification's grammar.
func ValidTag(tag string) bool { return tagRE.MatchString(tag) }

// ReservedTag reports whether a valid tag would collide with a folder the
// layout keeps beside tag folders: _uploads, as on Artifactory. A digest
// folder needs no reservation, since no tag may hold its colon, and
// sha256__<hex> is an ordinary tag, as in a 7.x local repository (research
// 23, 8).
func ReservedTag(tag string) bool { return tag == UploadsFolder }

// digestPrefix starts the name of a digest folder in a local repository:
// the digest itself, colon and all, the exact path jf docker build searches
// for a platform manifest (research 23, 5.1). A remote repository's cache
// names the same folder with blobPrefix instead, library/<image>/sha256__<hex>.
// Caching images (P9) adds that form here, in DigestFolder and
// IsDigestFolder, through which every reader of the layout names and
// recognises digest folders.
const digestPrefix = "sha256:"

// DigestFolder is the folder below an image of the manifest pushed by its
// digest, whose SHA-256 is hex: every platform manifest of a
// multi-architecture push, and a tag's previous manifest kept by Tag
// Retention.
func DigestFolder(hex string) string { return digestPrefix + hex }

// IsDigestFolder reports whether a folder below an image is a digest
// folder (a push by digest, a platform manifest or a retained version),
// which is never a tag.
func IsDigestFolder(folder string) bool { return strings.HasPrefix(folder, digestPrefix) }

// FindManifest returns the stored manifest whose SHA-256 is hex in one of
// the image name's own folders, a tag folder or a digest folder, each a
// direct child of name, as FindBlob finds blobs. kernel.ErrNotFound when
// there is none.
func FindManifest(
	ctx context.Context,
	items port.ItemStore,
	repoKey, name, hex string,
) (model.Item, error) {
	q := manifestCopies(repoKey, name, hex)
	q.Limit, q.HasLimit = 1, true
	hits, err := items.Search(ctx, &q, aql.Options{})
	if err != nil {
		return model.Item{}, fmt.Errorf("docker: find manifest %s in %s: %w", hex, name, err)
	}
	if len(hits) == 0 {
		return model.Item{}, fmt.Errorf("docker: manifest %s in %s: %w",
			hex, name, kernel.ErrNotFound)
	}
	return hits[0].Item, nil
}

// FindManifests returns every file FindManifest could return for the
// manifest hex: a copy lies in each tag folder that holds it, and a pull by
// digest may serve any copy the caller may read.
func FindManifests(
	ctx context.Context,
	items port.ItemStore,
	repoKey, name, hex string,
) ([]model.Item, error) {
	q := manifestCopies(repoKey, name, hex)
	hits, err := items.Search(ctx, &q, aql.Options{})
	if err != nil {
		return nil, fmt.Errorf("docker: find copies of manifest %s in %s: %w", hex, name, err)
	}
	out := make([]model.Item, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.Item)
	}
	return out, nil
}

// manifestCopies is the search for the files holding the manifest hex in the
// image name's own folders.
func manifestCopies(repoKey, name, hex string) aql.Query {
	return aql.Query{Criteria: aql.And{
		aql.RepoSet{Refs: []aql.RepoRef{{Key: repoKey}}},
		&aql.FieldCriterion{Field: aql.FieldType, Op: aql.OpEq, Text: "file"},
		&aql.FieldCriterion{Field: aql.FieldSHA256, Op: aql.OpEq, Text: hex},
		aql.Or{
			&aql.FieldCriterion{Field: aql.FieldName, Op: aql.OpEq, Text: ManifestFile},
			&aql.FieldCriterion{Field: aql.FieldName, Op: aql.OpEq, Text: ListManifestFile},
		},
		&aql.FieldCriterion{Field: aql.FieldPath, Op: aql.OpMatch, Text: name + "/*"},
		&aql.FieldCriterion{
			Field: aql.FieldDepth, Op: aql.OpEq, Number: int64(strings.Count(name, "/") + 3),
		},
	}}
}
