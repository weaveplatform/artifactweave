package api

import (
	"context"
	"time"
)

// BundleSubject is the signed statement of a release bundle v2 version,
// the file the version's evidence is about.
type BundleSubject struct {
	Repository, Path string
	// SHA256 is empty for a version that was never signed: a draft, and one
	// whose creation failed before its statement was stored.
	SHA256        string
	Name, Version string
	Stage         string // the current stage, "" when never promoted
	Draft         bool
}

// BundleVersions finds release bundle v2 versions. The releases module
// implements it, and internal/app hands it over once both modules exist.
// It checks no permission: its caller asks Read on the bundle first, and
// refuses a caller without it whether or not the version exists.
type BundleVersions interface {
	// ByName returns the version of a bundle of project, "" or "default"
	// for none. kernel.ErrNotFound when it is not recorded.
	ByName(ctx context.Context, project, name, version string) (BundleSubject, error)
	// ByPath returns the version whose statement is the file at path of
	// repository, and false when path is no recorded version's statement.
	ByPath(ctx context.Context, repository, path string) (BundleSubject, bool, error)
}

// Generated is evidence the server itself writes about a stored file. No
// permission is checked: what led to it was permitted.
type Generated struct {
	Repository, SubjectPath string
	Name                    string // the file's name, such as "promotion-1798658853821.json"
	Envelope                []byte // a signed DSSE envelope
	KeyAlias                string // the key pair that signed it
	ProviderID              string
	CreatedBy               string
	CreatedAt               time.Time
}

// Recorder stores and removes evidence on the server's behalf. Every
// method joins the transaction in ctx.
type Recorder interface {
	// Record stores g beside the evidence clients attached to the file, as a
	// record with Evidence.Generated set. Its signature is not judged, then
	// or later: a pair of the server is not a trusted key. kernel.ErrConflict
	// when the file already has evidence of that name, which leaves the
	// transaction in ctx usable; kernel.ErrNotFound when the file is not
	// there, and kernel.ErrInvalid when the envelope is no signed statement
	// about its present content.
	Record(ctx context.Context, g Generated) (Evidence, error)
	// Remove removes the evidence called name about the file at subjectPath,
	// its document and its record. None there is not an error.
	Remove(ctx context.Context, repository, subjectPath, name string) error
	// RemoveSubject removes all evidence about the file at subjectPath,
	// whoever made it and whatever content it is about. The file itself may
	// be gone already.
	RemoveSubject(ctx context.Context, repository, subjectPath string) error
}
