package api

import "context"

// BundlePut is a file that release bundle signing or distribution places.
type BundlePut struct {
	Repository string
	// Path is repository-relative, without a leading slash.
	Path string
	// SHA256 names content the blob store already holds.
	SHA256 string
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
	// at that path as a deploy does. Any local or federated repository
	// takes it, of any package type, since an edge places a bundle's files
	// wherever it names. Errors: kernel.ErrNotFound when the repository
	// does not exist; an error wrapping kernel.ErrInvalid when no content
	// has that SHA-256, or the path, the SHA-256 or the repository's class
	// cannot take a file; kernel.ErrConflict when a folder is in the way. A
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
