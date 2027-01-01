package api

import (
	"context"
	"errors"
	"io"
)

// ErrNoContent is a BundleItems.Put whose SHA-256 names content the blob
// store no longer holds: the source was removed and collected after the
// bundle froze its list. It is returned wrapped beside kernel.ErrInvalid,
// so a caller that must tell it apart from a malformed request (release
// bundle storing, which records it rather than retrying) matches it with
// errors.Is.
var ErrNoContent = errors.New("no stored content has the checksum")

// BundlePut is a file that release bundle signing or distribution places.
type BundlePut struct {
	Repository string
	// Path is repository-relative, without a leading slash.
	Path string
	// SHA256 names content the blob store already holds. With Content it
	// is optional and, when set, must be Content's.
	SHA256 string
	// Content, when not nil, is the file's bytes, stored as given rather
	// than found by SHA256: what signing writes itself, the signed
	// manifest, is held nowhere before it.
	Content []byte
	// Properties become the file's whole property set, replacing any it had.
	Properties map[string][]string
}

// BundleContent is content an edge received for a release bundle and holds
// until the bundle is complete: its checksums as the source sent them and
// its size.
type BundleContent struct {
	SHA256 string
	SHA1   string
	MD5    string
	Size   int64
}

// BundleItems places and removes the content of release bundles: signing's
// copy into a releasebundles storing repository, and an edge's placing and
// removal of what it received (decision 0023). It is the only writer a
// releasebundles repository admits.
//
// Each call joins the transaction ctx carries, marks the write as a bundle
// write, runs the format's hooks as a client's write does, reports the
// change to the ItemFeed as a local change (so a federated repository
// sends it to its other members) and publishes the usual item events.
//
// It checks no caller permission: the releases module authorises the
// bundle operation before it calls (product baseline rule 10), so a caller
// that has not done so must not reach it.
type BundleItems interface {
	// Put stores the file at p.Path of p.Repository from the content held
	// under p.SHA256, creating the folders above it and replacing a file
	// at that path as a deploy does, or from p.Content when it is set. Any
	// local or federated repository takes it, of any package type, since
	// an edge places a bundle's files wherever it names. Errors:
	// kernel.ErrNotFound when the repository does not exist; an error
	// wrapping kernel.ErrInvalid and ErrNoContent when no content has that
	// SHA-256; one wrapping kernel.ErrInvalid when the path, the SHA-256
	// or the repository's class cannot take a file; kernel.ErrConflict when a folder is in the way. A
	// format's refusal (a repository's blackout or include and exclude
	// patterns) is returned as the format made it.
	Put(ctx context.Context, p BundlePut) error
	// Open opens the content of the file at path of the repository: how the
	// releases module reads back the signed statement it stored.
	// kernel.ErrNotFound when the repository does not exist, and for nothing
	// or a folder at the path.
	Open(ctx context.Context, repository, path string) (io.ReadCloser, error)
	// Properties returns every property of the file at path of the
	// repository, none as an empty map: how the releases module keeps the
	// properties of a version's signed statement across a delete and a
	// restore, since no record of its own holds them. kernel.ErrNotFound
	// when the repository does not exist, and for nothing or a folder at
	// the path.
	Properties(ctx context.Context, repository, path string) (map[string][]string, error)
	// SHA256 returns the SHA-256 of the file at path of the repository: how
	// a promotion tells a target path that is free from one that holds the
	// content it brings, or other content. kernel.ErrNotFound when the
	// repository does not exist, and for nothing or a folder at the path.
	SHA256(ctx context.Context, repository, path string) (string, error)
	// SetProperties makes properties the whole property set of the file at
	// path of the repository, as Put does, without writing the file: what a
	// promotion does to a target that already holds the content it brings.
	// It is a change of properties and no deploy, so the protection of a
	// promoted file does not refuse it. kernel.ErrNotFound when the
	// repository does not exist, and for nothing or a folder at the path.
	SetProperties(ctx context.Context, repository, path string, properties map[string][]string) error
	// Delete removes the file at path of the repository, into the trash
	// can when it is on. Nothing at path is not an error; a folder at path
	// is kernel.ErrConflict.
	Delete(ctx context.Context, repository, path string) error
	// Hold takes a reference on content the blob store holds, so garbage
	// collection keeps it and Put finds it before any file refers to it:
	// what an edge stages until the bundle is complete (DIST-03). Content
	// the blob index already records keeps its recorded checksums; other
	// content is recorded with c's. Each Hold takes one reference, which
	// one Release drops. Errors: an error wrapping kernel.ErrInvalid when
	// c has no SHA-256, the blob store does not hold the content, or the
	// index records it with another size. Content garbage collection is
	// removing at that moment is an error that is neither, which a retry
	// after the content is fetched again clears.
	Hold(ctx context.Context, c BundleContent) error
	// Release drops one reference Hold took on the content sha256. Content
	// with no reference left is collected as any unreferenced content is.
	Release(ctx context.Context, sha256 string) error
	// DeleteFolder removes the folder at path of the repository with
	// everything below it, as Delete removes a file: the Artifactory view's
	// delete of a source version's folder in its storing repository.
	// Nothing at path is not an error; a file at path is
	// kernel.ErrConflict.
	DeleteFolder(ctx context.Context, repository, path string) error
	// PruneFolder removes the folder at path of the repository when it
	// holds nothing, then each folder above it the removal leaves empty,
	// stopping at the first that still holds an item and never removing
	// the repository's root: an edge's tidy-up after a remote delete
	// (DIST-06). Nothing at path, or a file there, removes nothing.
	PruneFolder(ctx context.Context, repository, path string) error
}
