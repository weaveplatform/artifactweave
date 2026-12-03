package bundlev1

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

// The entries of an export archive (RB-07). The layout is artifactweave's
// own [I]: JFrog does not document its export archive, and P37 owns
// interoperability with it. ArchiveManifest is the canonical manifest the
// signature covers, byte for byte; ArchiveBlobs holds each distinct
// artifact content once, named by its SHA-256.
const (
	ArchiveManifest  = "manifest.json"
	ArchiveSignature = "manifest.json.asc"
	ArchiveJWS       = "manifest.jws"
	ArchiveBundle    = "bundle.json"
	ArchiveBlobs     = "artifacts/"
)

// The types bundle.json states. An import takes ArchiveTypeV1 alone and
// names a v2 archive in its refusal, as Artifactory's import refuses one.
const (
	ArchiveTypeV1 = "release_bundle_v1"
	ArchiveTypeV2 = "release_bundle_v2"
)

// ArchiveLimits bound what reading an archive may cost. Every size an
// archive's headers give is its writer's claim, so the reader counts the
// bytes it actually decompresses.
type ArchiveLimits struct {
	// Entries bounds how many entries the archive may hold.
	Entries int
	// Metadata bounds each of the manifest, signature, JWS and bundle.json.
	Metadata int64
}

// DefaultArchiveLimits are the bounds an import reads with [I]: a bundle
// of up to 100000 distinct artifacts, and metadata of up to 64 MiB each,
// which holds the manifest of that many artifacts.
var DefaultArchiveLimits = ArchiveLimits{Entries: 100_004, Metadata: 64 << 20}

// ArchiveBundleInfo is bundle.json: the version's record beside the signed
// manifest, and what the manifest does not carry of each artifact (its
// other checksums and its size). Name and version must be the manifest's.
type ArchiveBundleInfo struct {
	Type                string              `json:"type"`
	Name                string              `json:"name"`
	Version             string              `json:"version"`
	Description         string              `json:"description,omitempty"`
	ReleaseNotes        *model.ReleaseNotes `json:"release_notes,omitempty"`
	SourceArtifactoryID string              `json:"source_artifactory_id,omitempty"`
	Artifacts           []ArchiveArtifact   `json:"artifacts"`
}

// ArchiveArtifact is one artifact of bundle.json: where it is placed, its
// checksums, size and properties.
type ArchiveArtifact struct {
	TargetPath string                 `json:"target_path"`
	SHA256     string                 `json:"sha256"`
	SHA1       string                 `json:"sha1,omitempty"`
	MD5        string                 `json:"md5,omitempty"`
	Size       int64                  `json:"size"`
	Props      []model.PropertyValues `json:"props,omitempty"`
}

// BlobOpener opens stored content by SHA-256: the blob store.
type BlobOpener interface {
	Open(ctx context.Context, sha256 string) (io.ReadSeekCloser, blob.Info, error)
}

// errUnsignedManifest and errContentSize refuse an export whose version or
// content changed under it; neither is the caller's to correct.
var (
	errUnsignedManifest = errors.New("its manifest is not the one it was signed over")
	errContentSize      = errors.New("the stored content's size differs from the manifest's")
)

// WriteArchive writes v, a signed version, as an export archive to w: its
// canonical manifest, signature, JWS, bundle.json and each distinct
// artifact content once, read from blobs. A version whose canonical
// manifest is not the one it was signed over is refused before anything is
// written, since the archive could never verify.
func WriteArchive(ctx context.Context, w io.Writer, v Version, blobs BlobOpener) error {
	b := v.Bundle
	canonical := signing.Canonical(b, v.Artifacts)
	if len(b.Signature) == 0 || signing.Digest(canonical) != b.ManifestSHA256 {
		return fmt.Errorf("release bundle %s/%s: %w", b.Name, b.Version, errUnsignedManifest)
	}
	info := ArchiveBundleInfo{
		Type: ArchiveTypeV1, Name: b.Name, Version: b.Version, Description: b.Description,
		SourceArtifactoryID: b.SourceArtifactoryID, Artifacts: make([]ArchiveArtifact, 0, len(v.Artifacts)),
	}
	if b.Notes != (model.ReleaseNotes{}) {
		notes := b.Notes
		info.ReleaseNotes = &notes
	}
	sizes := map[string]int64{}
	for _, a := range v.Artifacts {
		info.Artifacts = append(info.Artifacts, ArchiveArtifact{
			TargetPath: a.TargetPath, SHA256: a.Checksums.SHA256, SHA1: a.Checksums.SHA1, MD5: a.Checksums.MD5,
			Size: a.Size, Props: a.Props,
		})
		sizes[a.Checksums.SHA256] = a.Size
	}
	infoJSON, err := json.Marshal(info)
	if err != nil {
		return fmt.Errorf("encode bundle.json: %w", err)
	}
	zw := zip.NewWriter(w)
	for _, f := range []struct {
		name string
		body []byte
	}{
		{ArchiveManifest, canonical},
		{ArchiveSignature, b.Signature},
		{ArchiveJWS, []byte(b.ManifestJWS)},
		{ArchiveBundle, infoJSON},
	} {
		ew, err := zw.Create(f.name)
		if err == nil {
			_, err = ew.Write(f.body)
		}
		if err != nil {
			return fmt.Errorf("write %s: %w", f.name, err)
		}
	}
	shas := make([]string, 0, len(sizes))
	for sha := range sizes {
		shas = append(shas, sha)
	}
	slices.Sort(shas)
	for _, sha := range shas {
		if err := writeBlob(ctx, zw, blobs, sha, sizes[sha]); err != nil {
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return fmt.Errorf("finish the archive: %w", err)
	}
	return nil
}

// writeBlob copies one content into the archive, stored rather than
// deflated: artifacts are mostly compressed already.
func writeBlob(ctx context.Context, zw *zip.Writer, blobs BlobOpener, sha string, size int64) error {
	r, info, err := blobs.Open(ctx, sha)
	if err != nil {
		return fmt.Errorf("open the content %s: %w", sha, err)
	}
	defer func() { _ = r.Close() }()
	if info.Size != size {
		return fmt.Errorf("the content %s has %d bytes, not %d: %w", sha, info.Size, size, errContentSize)
	}
	ew, err := zw.CreateHeader(&zip.FileHeader{Name: ArchiveBlobs + sha, Method: zip.Store})
	if err != nil {
		return fmt.Errorf("write the content %s: %w", sha, err)
	}
	if _, err := io.Copy(ew, r); err != nil {
		return fmt.Errorf("write the content %s: %w", sha, err)
	}
	return nil
}

// Archive is an export archive opened for import: its metadata read and
// checked against each other, its contents not yet read.
type Archive struct {
	Info      ArchiveBundleInfo
	Manifest  []byte
	Signature []byte
	JWS       string
	blobs     map[string]*zip.File
	sizes     map[string]int64
}

// OpenArchive reads the archive in r of size bytes within limits. An
// archive that is not a zip, holds an entry twice, misses or adds an entry,
// is a release bundle v2 archive, or whose bundle.json does not describe
// its contents is an invalid error naming the fault.
func OpenArchive(r io.ReaderAt, size int64, limits ArchiveLimits) (*Archive, error) {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, invalidf("the file is not a release bundle archive: %v", err)
	}
	if len(zr.File) > limits.Entries {
		return nil, invalidf("the archive holds more than %d entries", limits.Entries)
	}
	a := &Archive{blobs: map[string]*zip.File{}, sizes: map[string]int64{}}
	meta := map[string]*zip.File{}
	for _, f := range zr.File {
		name := f.Name
		sha, isBlob := strings.CutPrefix(name, ArchiveBlobs)
		switch {
		case isBlob && validSHA256(sha):
			if a.blobs[sha] != nil {
				return nil, invalidf("the archive holds %s twice", name)
			}
			a.blobs[sha] = f
		case name == ArchiveManifest, name == ArchiveSignature, name == ArchiveJWS, name == ArchiveBundle:
			if meta[name] != nil {
				return nil, invalidf("the archive holds %s twice", name)
			}
			meta[name] = f
		default:
			return nil, invalidf("the archive holds an unexpected entry %q", name)
		}
	}
	read := func(name string) ([]byte, error) {
		f := meta[name]
		if f == nil {
			return nil, invalidf("the archive has no %s", name)
		}
		return readEntry(f, limits.Metadata)
	}
	info, err := read(ArchiveBundle)
	if err != nil {
		return nil, err
	}
	if err := decodeInfo(info, &a.Info); err != nil {
		return nil, err
	}
	if a.Manifest, err = read(ArchiveManifest); err != nil {
		return nil, err
	}
	if a.Signature, err = read(ArchiveSignature); err != nil {
		return nil, err
	}
	jws, err := read(ArchiveJWS)
	if err != nil {
		return nil, err
	}
	a.JWS = string(jws)
	return a, a.checkContents()
}

// decodeInfo reads bundle.json strictly: a type other than v1's is refused
// first, so a v2 archive is named as one whatever else it holds.
func decodeInfo(raw []byte, info *ArchiveBundleInfo) error {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return invalidf("%s is not JSON: %v", ArchiveBundle, err)
	}
	switch head.Type {
	case ArchiveTypeV1:
	case ArchiveTypeV2:
		return invalidf("the archive holds a release bundle v2, which this import does not take")
	default:
		return invalidf("%s states type %q, not %s", ArchiveBundle, head.Type, ArchiveTypeV1)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(info); err != nil {
		return invalidf("%s: %v", ArchiveBundle, err)
	}
	if info.Name == "" || info.Version == "" {
		return invalidf("%s names no release bundle version", ArchiveBundle)
	}
	return nil
}

// checkContents requires bundle.json's artifacts and the archive's
// contents to match one for one: every artifact's content present with one
// size, and no content no artifact names.
func (a *Archive) checkContents() error {
	paths := map[string]bool{}
	for _, art := range a.Info.Artifacts {
		switch {
		case !validSHA256(art.SHA256) || art.Size < 0:
			return invalidf("%s: artifact %q has no valid SHA-256 and size", ArchiveBundle, art.TargetPath)
		case paths[art.TargetPath]:
			return invalidf("%s lists %q twice", ArchiveBundle, art.TargetPath)
		case a.blobs[art.SHA256] == nil:
			return invalidf("the archive has no content for %q (%s%s)", art.TargetPath, ArchiveBlobs, art.SHA256)
		}
		if size, ok := a.sizes[art.SHA256]; ok && size != art.Size {
			return invalidf("%s gives the content %s two sizes", ArchiveBundle, art.SHA256)
		}
		paths[art.TargetPath] = true
		a.sizes[art.SHA256] = art.Size
	}
	for sha := range a.blobs {
		if _, ok := a.sizes[sha]; !ok {
			return invalidf("the archive holds %s%s, which no artifact names", ArchiveBlobs, sha)
		}
	}
	return nil
}

// Contents lists the archive's distinct contents by SHA-256, sorted, with
// the size bundle.json gives each.
func (a *Archive) Contents() []ArchiveArtifact {
	out := make([]ArchiveArtifact, 0, len(a.sizes))
	for sha, size := range a.sizes {
		out = append(out, ArchiveArtifact{SHA256: sha, Size: size})
	}
	slices.SortFunc(out, func(x, y ArchiveArtifact) int { return strings.Compare(x.SHA256, y.SHA256) })
	return out
}

// OpenContent opens the content sha256 for reading: at most the size
// bundle.json gives it, and an error at the end if the entry holds a
// different number of bytes.
func (a *Archive) OpenContent(sha256 string) (io.ReadCloser, error) {
	f := a.blobs[sha256]
	if f == nil {
		return nil, invalidf("the archive has no content %s", sha256)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, invalidf("the archive's content %s cannot be read: %v", sha256, err)
	}
	return &exactReader{rc: rc, left: a.sizes[sha256], sha: sha256}, nil
}

// exactReader passes exactly left bytes through and refuses an entry that
// holds more or fewer: a decompressed entry is never trusted to be the
// size its header claims.
type exactReader struct {
	rc   io.ReadCloser
	left int64
	sha  string
}

func (r *exactReader) Read(p []byte) (int, error) {
	if r.left == 0 {
		// One read past the size: it finds a longer entry, and at the
		// entry's end the zip reader checks its CRC-32.
		var one [1]byte
		n, err := r.rc.Read(one[:])
		switch {
		case n > 0:
			return 0, invalidf("the archive's content %s is longer than its size", r.sha)
		case err != nil && !errors.Is(err, io.EOF):
			return 0, invalidf("the archive's content %s cannot be read: %v", r.sha, err)
		}
		return 0, io.EOF
	}
	if int64(len(p)) > r.left {
		p = p[:r.left]
	}
	n, err := r.rc.Read(p)
	r.left -= int64(n)
	if errors.Is(err, io.EOF) && r.left > 0 {
		return n, invalidf("the archive's content %s is shorter than its size", r.sha)
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return n, invalidf("the archive's content %s cannot be read: %v", r.sha, err)
	}
	return n, nil
}

func (r *exactReader) Close() error { return r.rc.Close() } //nolint:wrapcheck // a zip entry's close

// readEntry reads one metadata entry, refusing it past limit bytes.
func readEntry(f *zip.File, limit int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, invalidf("the archive's %s cannot be read: %v", f.Name, err)
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(io.LimitReader(rc, limit+1))
	switch {
	case err != nil:
		return nil, invalidf("the archive's %s cannot be read: %v", f.Name, err)
	case int64(len(b)) > limit:
		return nil, invalidf("the archive's %s is larger than %d bytes", f.Name, limit)
	}
	return b, nil
}

// validSHA256 reports whether s is a lower-case hex SHA-256.
func validSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
