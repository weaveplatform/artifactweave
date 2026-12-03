package bundlev1

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/md5"  //nolint:gosec // a checksum the archive states
	"crypto/sha1" //nolint:gosec // as MD5
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	blobfs "github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

// sums are content's checksums.
func sums(content string) kernel.Checksums {
	s256, s1, m5 := sha256.Sum256([]byte(content)), sha1.Sum([]byte(content)), md5.Sum([]byte(content)) //nolint:gosec // checksums
	return kernel.Checksums{SHA256: hex.EncodeToString(s256[:]), SHA1: hex.EncodeToString(s1[:]), MD5: hex.EncodeToString(m5[:])}
}

// putBlob stores content in s.
func putBlob(t *testing.T, s blob.Store, content string) {
	t.Helper()
	up, err := s.BeginUpload(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := up.Append(t.Context(), strings.NewReader(content)); err != nil {
		t.Fatal(err)
	}
	if _, err := up.Commit(t.Context(), blob.Digests{}); err != nil {
		t.Fatal(err)
	}
}

// exportable is app/1 SIGNED over three artifacts, two of one content,
// whose contents blobs holds. Its signature is not one: export carries it
// as stored.
func exportable(t *testing.T) (Version, blob.Store) {
	t.Helper()
	s, err := blobfs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	art := func(target, content string, props ...model.PropertyValues) model.BundleArtifact {
		return model.BundleArtifact{
			SourcePath: "libs/" + target, TargetPath: "prod/" + target, Checksums: sums(content),
			Size: int64(len(content)), Props: props,
		}
	}
	arts := []model.BundleArtifact{
		art("a.jar", "content A", model.PropertyValues{Key: "k", Values: []string{"v"}}),
		art("b.jar", "content B"),
		art("c.jar", "content A"),
	}
	for _, c := range []string{"content A", "content B"} {
		putBlob(t, s, c)
	}
	b := model.ReleaseBundle{
		Name: "app", Version: "1", Description: "d", Notes: model.ReleaseNotes{Syntax: "markdown", Content: "n"},
		State: model.BundleSigned, Origin: model.BundleSource, Signature: []byte("sig"), ManifestJWS: "h.p.s",
		SourceArtifactoryID: "jfrt@src",
	}
	b.ManifestSHA256 = signing.Digest(signing.Canonical(b, arts))
	return Version{Bundle: b, Artifacts: arts}, s
}

func writeArchive(t *testing.T, v Version, s BlobOpener) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := WriteArchive(t.Context(), &out, v, s); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// zipOf writes entries, in order, as a zip.
func zipOf(t *testing.T, entries ...[2]string) []byte {
	t.Helper()
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	for _, e := range entries {
		w, err := zw.Create(e[0])
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(e[1]))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// entriesOf reads an archive's entries in order.
func entriesOf(t *testing.T, raw []byte) [][2]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	var out [][2]string
	for _, f := range zr.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		out = append(out, [2]string{f.Name, string(b)})
	}
	return out
}

// edited is raw's archive with edit applied to each entry; an entry edit
// drops is left out.
func edited(t *testing.T, raw []byte, edit func(e [2]string) ([2]string, bool)) []byte {
	t.Helper()
	var keep [][2]string
	for _, e := range entriesOf(t, raw) {
		if e, ok := edit(e); ok {
			keep = append(keep, e)
		}
	}
	return zipOf(t, keep...)
}

func open(t *testing.T, raw []byte) (*Archive, error) {
	t.Helper()
	return OpenArchive(bytes.NewReader(raw), int64(len(raw)), DefaultArchiveLimits)
}

// TestUnitArchiveRoundTrip: an archive holds the canonical manifest, the
// signature, the JWS, bundle.json and each distinct content once, and
// reads back as written.
func TestUnitArchiveRoundTrip(t *testing.T) {
	v, s := exportable(t)
	raw := writeArchive(t, v, s)
	var names []string
	for _, e := range entriesOf(t, raw) {
		names = append(names, e[0])
	}
	a, b := sums("content A").SHA256, sums("content B").SHA256
	first, second := min(a, b), max(a, b)
	want := []string{ArchiveManifest, ArchiveSignature, ArchiveJWS, ArchiveBundle, ArchiveBlobs + first, ArchiveBlobs + second}
	if strings.Join(names, " ") != strings.Join(want, " ") {
		t.Fatalf("entries %v, want %v", names, want)
	}
	got, err := open(t, raw)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Manifest, signing.Canonical(v.Bundle, v.Artifacts)) || string(got.Signature) != "sig" || got.JWS != "h.p.s" {
		t.Fatalf("metadata %q %q %q", got.Manifest, got.Signature, got.JWS)
	}
	i := got.Info
	if i.Type != ArchiveTypeV1 || i.Name != "app" || i.Version != "1" || i.Description != "d" ||
		i.ReleaseNotes == nil || i.ReleaseNotes.Content != "n" || i.SourceArtifactoryID != "jfrt@src" ||
		len(i.Artifacts) != 3 || i.Artifacts[0].TargetPath != "prod/a.jar" || i.Artifacts[0].Props[0].Key != "k" ||
		i.Artifacts[1].SHA1 != sums("content B").SHA1 || i.Artifacts[1].Size != 9 {
		t.Fatalf("bundle.json %+v", i)
	}
	if c := got.Contents(); len(c) != 2 || c[0].SHA256 != first || c[0].Size != 9 {
		t.Fatalf("contents %+v", c)
	}
	r, err := got.OpenContent(a)
	if err != nil {
		t.Fatal(err)
	}
	if body, err := io.ReadAll(r); err != nil || string(body) != "content A" {
		t.Fatalf("content A = %q, %v", body, err)
	}
	_ = r.Close()
	if _, err := got.OpenContent(strings.Repeat("0", 64)); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("an absent content: %v", err)
	}

	// Without release notes, bundle.json has none.
	v.Bundle.Notes = model.ReleaseNotes{}
	if got, err := open(t, writeArchive(t, v, s)); err != nil || got.Info.ReleaseNotes != nil {
		t.Fatalf("no notes: %+v, %v", got, err)
	}
}

// failingBlobs fails Open, or answers a size other than the content's.
type failingBlobs struct {
	BlobOpener
	err  error
	size int64
}

func (f failingBlobs) Open(ctx context.Context, sha string) (io.ReadSeekCloser, blob.Info, error) {
	if f.err != nil {
		return nil, blob.Info{}, f.err
	}
	r, info, err := f.BlobOpener.Open(ctx, sha)
	info.Size = f.size
	return r, info, err //nolint:wrapcheck // the test double passes the store's error
}

// failingWriter fails every write after n bytes.
type failingWriter struct{ n int }

func (w *failingWriter) Write(p []byte) (int, error) {
	if len(p) > w.n {
		return 0, errors.New("disk full")
	}
	w.n -= len(p)
	return len(p), nil
}

// TestUnitWriteArchiveRefusals: a version whose manifest is not the signed
// one, or that has no signature, is refused before anything is written; a
// content the store lacks, or holds at another size, and a failed write
// are errors.
func TestUnitWriteArchiveRefusals(t *testing.T) {
	v, s := exportable(t)
	for name, mutate := range map[string]func(*Version){
		"unsigned": func(v *Version) { v.Bundle.Signature = nil },
		"changed":  func(v *Version) { v.Artifacts = v.Artifacts[:1] },
	} {
		w := v
		w.Artifacts = append([]model.BundleArtifact{}, v.Artifacts...)
		mutate(&w)
		var out bytes.Buffer
		if err := WriteArchive(t.Context(), &out, w, s); err == nil || out.Len() != 0 {
			t.Errorf("%s: %v, wrote %d bytes", name, err, out.Len())
		}
	}
	if err := WriteArchive(t.Context(), io.Discard, v, failingBlobs{err: blob.ErrNotFound}); !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("a missing content: %v", err)
	}
	if err := WriteArchive(t.Context(), io.Discard, v, failingBlobs{BlobOpener: s, size: 1}); err == nil ||
		!strings.Contains(err.Error(), "has 1 bytes") {
		t.Errorf("a content of another size: %v", err)
	}
	for _, n := range []int{0, 200, 1200} {
		if err := WriteArchive(t.Context(), &failingWriter{n: n}, v, s); err == nil {
			t.Errorf("a write failing after %d bytes succeeded", n)
		}
	}
}

// TestUnitOpenArchiveRefusals: what is not a valid v1 archive is refused,
// naming the fault, before any content is read.
func TestUnitOpenArchiveRefusals(t *testing.T) {
	v, s := exportable(t)
	raw := writeArchive(t, v, s)
	shaA := sums("content A").SHA256
	replace := func(name, body string) []byte {
		return edited(t, raw, func(e [2]string) ([2]string, bool) {
			if e[0] == name {
				e[1] = body
			}
			return e, true
		})
	}
	drop := func(name string) []byte {
		return edited(t, raw, func(e [2]string) ([2]string, bool) { return e, e[0] != name })
	}
	add := func(name, body string) []byte {
		return zipOf(t, append(entriesOf(t, raw), [2]string{name, body})...)
	}
	info := string(entriesOf(t, raw)[3][1])
	for name, c := range map[string]struct {
		raw  []byte
		want string
	}{
		"not a zip":        {[]byte("not a zip"), "not a release bundle archive"},
		"no bundle.json":   {drop(ArchiveBundle), "has no bundle.json"},
		"no manifest":      {drop(ArchiveManifest), "has no manifest.json"},
		"no signature":     {drop(ArchiveSignature), "has no manifest.json.asc"},
		"no JWS":           {drop(ArchiveJWS), "has no manifest.jws"},
		"no content":       {drop(ArchiveBlobs + shaA), "has no content for"},
		"extra content":    {add(ArchiveBlobs+strings.Repeat("0", 64), "x"), "which no artifact names"},
		"unexpected":       {add("readme.txt", "x"), `unexpected entry "readme.txt"`},
		"bad blob name":    {add(ArchiveBlobs+"ABC", "x"), "unexpected entry"},
		"twice":            {add(ArchiveManifest, "x"), "holds manifest.json twice"},
		"blob twice":       {add(ArchiveBlobs+shaA, "x"), "twice"},
		"v2":               {replace(ArchiveBundle, `{"type":"release_bundle_v2"}`), "release bundle v2"},
		"other type":       {replace(ArchiveBundle, `{"type":"other"}`), `type "other"`},
		"not JSON":         {replace(ArchiveBundle, `{`), "is not JSON"},
		"unknown field":    {replace(ArchiveBundle, strings.Replace(info, `"type"`, `"extra":1,"type"`, 1)), "unknown field"},
		"no name":          {replace(ArchiveBundle, `{"type":"release_bundle_v1","artifacts":[]}`), "names no release bundle"},
		"bad sha":          {replace(ArchiveBundle, strings.Replace(info, shaA, "x", 1)), "no valid SHA-256"},
		"path twice":       {replace(ArchiveBundle, strings.Replace(info, "prod/b.jar", "prod/a.jar", 1)), "lists \"prod/a.jar\" twice"},
		"two sizes":        {replace(ArchiveBundle, strings.Replace(info, `"size":9`, `"size":8`, 1)), "two sizes"},
		"negative size":    {replace(ArchiveBundle, strings.Replace(info, `"size":9`, `"size":-1`, 1)), "no valid SHA-256"},
		"too big metadata": {replace(ArchiveSignature, strings.Repeat("x", 100)), "larger than"},
	} {
		limits := DefaultArchiveLimits
		if name == "too big metadata" {
			limits.Metadata = 99
		}
		_, err := OpenArchive(bytes.NewReader(c.raw), int64(len(c.raw)), limits)
		if !errors.Is(err, kernel.ErrInvalid) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	if _, err := OpenArchive(bytes.NewReader(raw), int64(len(raw)), ArchiveLimits{Entries: 5, Metadata: 1 << 20}); err == nil ||
		!strings.Contains(err.Error(), "more than 5 entries") {
		t.Errorf("too many entries: %v", err)
	}
}

// TestUnitArchiveContentBounded: a content is read to exactly the size
// bundle.json gives it; a longer or shorter entry is refused.
func TestUnitArchiveContentBounded(t *testing.T) {
	v, s := exportable(t)
	raw := writeArchive(t, v, s)
	shaB := sums("content B").SHA256
	for body, want := range map[string]string{"content BB": "longer", "content": "shorter"} {
		a, err := open(t, edited(t, raw, func(e [2]string) ([2]string, bool) {
			if e[0] == ArchiveBlobs+shaB {
				e[1] = body
			}
			return e, true
		}))
		if err != nil {
			t.Fatal(err)
		}
		r, err := a.OpenContent(shaB)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadAll(r); !errors.Is(err, kernel.ErrInvalid) || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %s", body, err, want)
		}
		_ = r.Close()
	}
}
