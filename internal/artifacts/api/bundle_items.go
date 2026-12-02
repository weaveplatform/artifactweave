package api

import (
	"context"
	"errors"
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
	// Delete removes the file at path of the repository, into the trash
	// can when it is on. Nothing at path is not an error; a folder at path
	// is kernel.ErrConflict.
	Delete(ctx context.Context, repository, path string) error
	// DeleteFolder removes the folder at path of the repository with
	// everything below it, as Delete removes a file: the Artifactory view's
	// delete of a source version's folder in its storing repository.
	// Nothing at path is not an error; a file at path is
	// kernel.ErrConflict.
	DeleteFolder(ctx context.Context, repository, path string) error
}
