package bundlev2

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/events"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// SnapshotKind is the work item that copies a new version's files into its
// folder, keyed "<repository>/<name>/<version>".
const SnapshotKind = "releases.snapshot-bundle-v2"

// Enqueuer is the work queue a create joins its snapshot to.
type Enqueuer interface {
	Enqueue(ctx context.Context, kind, key string, payload []byte) error
}

// RepositoryReader reads a repository's configuration by key.
type RepositoryReader interface {
	Get(ctx context.Context, key string) (repo.Config, error)
}

// Service creates release bundle v2 versions and reads them. Its caller
// has asked the request's decider first (authority.Authority.Allow); the
// service asks again, of the caller's authority as it is now, inside each
// transaction that writes.
type Service struct {
	Store     port.Store
	Authority authority.Authority
	Signer    Signer
	Sources   artifactsapi.BundleSources
	Items     artifactsapi.BundleItems
	// Storing finds and creates the storing repository of a project.
	Storing artifactsapi.ReleaseBundleRepositories
	// Repositories reads a storing repository a request names by its key
	// where that is not its project's; nil knows none.
	Repositories RepositoryReader
	Work         Enqueuer
	// Snapshot copies a version's files when a create asks to wait for it.
	Snapshot Snapshotter
	// Deleter removes a version for DeleteVersion.
	Deleter Deleter
	// UpdateWait is how long an update or a finalize of a draft waits for
	// the draft's lock before it answers 409; DefaultUpdateWait when zero.
	UpdateWait time.Duration
	// InstanceID is the statement's serviceId.
	InstanceID string
	// Now is the clock a version's creation time is read from; nil means
	// time.Now.
	Now func() time.Time
}

// snapshotRequest is a SnapshotKind item's payload: the version and nothing
// else.
type snapshotRequest struct {
	Repository string `json:"repository"`
	Name       string `json:"name"`
	Version    string `json:"version"`
}

// CreateRequest is a create whose form has been checked.
type CreateRequest struct {
	Key model.VersionKey
	// Project is the request's project, "" for none. It is the request's
	// own parameter, never read out of Key.Repository.
	Project string
	// KeyName is the signing key pair, "" for the default.
	KeyName string
	Tag     string
	Items   []SourceItem
	// Filters narrow the files of the sources (SourceRequest.Filters) and
	// are written to the statement as sent.
	Filters Filters
	// Draft makes a draft: a version that can take more sources, is not
	// signed and holds its unsigned document until it is finalized.
	Draft bool
	// FailFast and Manual are SourceRequest's.
	FailFast, Manual bool
	// DryRun checks the request and writes nothing.
	DryRun bool
	// Wait answers once the files are copied, where the default answers
	// once the version is recorded.
	Wait bool
}

func (s Service) now() time.Time {
	if s.Now != nil {
		return model.Millis(s.Now())
	}
	return model.Millis(time.Now())
}

func versionExists(k model.VersionKey) error {
	return apierror.New(http.StatusConflict, "Release Bundle version already exists: "+k.String())
}

// RecordNotFound is the captured answer of a read for a version that is not
// recorded.
func RecordNotFound(k model.VersionKey) error {
	return apierror.New(http.StatusNotFound,
		"Record not found, repository: "+k.Repository+", name: "+k.Name+", version: "+k.Version)
}

// Version returns the record of k, or RecordNotFound.
func (s Service) Version(ctx context.Context, k model.VersionKey) (model.Version, error) {
	v, err := s.Store.Versions().Get(ctx, k)
	if errors.Is(err, kernel.ErrNotFound) {
		return model.Version{}, RecordNotFound(k)
	}
	if err != nil {
		return model.Version{}, fmt.Errorf("read release bundle %s: %w", k, err)
	}
	return v, nil
}

// Create makes the version in.Key from in's sources and returns its
// record: STARTED, or COMPLETED when in.Wait let the copy finish; a draft
// is DRAFT either way. The order is the order a client can observe:
//
//   - the signing key pair is checked, which only reads;
//   - a version of the key, in any status, is 409, whatever the request's
//     sources are;
//   - the storing repository is found, and created on first use;
//   - the sources are resolved as the caller and narrowed by the filters. A
//     failure here is recorded as a FAILED version before it is answered;
//   - the statement is signed, outside any transaction, since the default
//     key pair may have to be created. A draft is not signed: its statement
//     and files are written as its unsigned document instead, and the pair
//     that was checked signs when the draft is finalized;
//   - one transaction records the version with its files, stores the
//     signed statement or the draft's document and queues the copy.
//
// A dry run stops after the sources and writes nothing: no record, no
// repository and no key pair.
func (s Service) Create(ctx context.Context, in CreateRequest) (model.Version, error) {
	v, files, sources, err := s.prepare(ctx, in)
	if err != nil || in.DryRun {
		return v, err
	}
	v.ArtifactCount = len(files)
	var content []byte
	path := v.Key.ManifestPath()
	if in.Draft {
		path = v.Key.DraftPath()
		content, err = draftContent(v, files, sources, in.Filters)
	} else {
		content, err = s.sign(ctx, in.KeyName, &v, files, sources, in.Filters)
	}
	if err != nil {
		return model.Version{}, err
	}
	if err := s.record(ctx, v, files, path, content); err != nil {
		return model.Version{}, err
	}
	if !in.Wait {
		return v, nil
	}
	// The work item stays queued: it finds the version COMPLETED and does
	// nothing, or finishes a copy this request could not.
	if err := s.Snapshot.Run(ctx, v.Key); err != nil {
		return model.Version{}, fmt.Errorf("snapshot of release bundle %s: %w", v.Key, err)
	}
	return s.Version(ctx, v.Key)
}

// Preview is a create's dry run: the checks of Create up to and including
// the sources and the filters, and the files the version would hold, in
// subject order. It writes nothing, whatever in.DryRun says.
func (s Service) Preview(ctx context.Context, in CreateRequest) (model.Version, []model.VersionFile, error) {
	in.DryRun = true
	v, files, _, err := s.prepare(ctx, in)
	return v, files, err
}

// prepare runs a create up to its sources: the checks in Create's order,
// the record the version would have and its files and sources. A source
// failure is recorded as a FAILED version, except by a dry run.
func (s Service) prepare(ctx context.Context, in CreateRequest) (model.Version, []model.VersionFile, []Source, error) {
	keyName, err := s.Signer.Resolve(ctx, in.KeyName)
	if err != nil {
		return model.Version{}, nil, nil, err
	}
	switch _, err := s.Store.Versions().Get(ctx, in.Key); {
	case err == nil:
		return model.Version{}, nil, nil, versionExists(in.Key)
	case !errors.Is(err, kernel.ErrNotFound):
		return model.Version{}, nil, nil, fmt.Errorf("read release bundle %s: %w", in.Key, err)
	}
	storing, err := s.storing(ctx, in)
	if err != nil {
		return model.Version{}, nil, nil, err
	}
	p, _ := kernel.FromContext(ctx)
	v := model.Version{
		Key: in.Key, ProjectKey: storing.ProjectKey, Origin: model.BundleSource, Status: model.VersionStarted,
		Tag: in.Tag, ServiceID: s.InstanceID, CreatedBy: p.Name, ReleaseStatus: model.PreRelease,
	}
	if in.Draft {
		// The pair the request named, or the default: the one that signs
		// when the draft is finalized without a header of its own.
		v.Status, v.KeyName = model.VersionDraft, keyName
	}
	v.Created = s.now()
	v.Updated = v.Created
	files, sources, err := s.Resolve(ctx, SourceRequest{
		Key: in.Key, Items: in.Items, FailFast: in.FailFast, Manual: in.Manual, FirstID: 1,
		Project: in.Project, Filters: in.Filters,
	})
	var failure *SourceFailure
	switch {
	case errors.As(err, &failure) && !in.DryRun:
		// A failed version is no draft, and no key pair signed anything.
		v.KeyName = ""
		return model.Version{}, nil, nil, s.fail(ctx, v, failure)
	case err != nil:
		return model.Version{}, nil, nil, err
	}
	return v, files, sources, nil
}

// errNoStoring is a request for a storing repository that is not there, in
// a dry run, which reports none.
var errNoStoring = errors.New("no storing repository")

// storing returns the storing repository of the request. The project's is
// created on first use, except by a dry run, which creates nothing and
// treats one that does not exist yet, or a project that does not, as no
// error. A repository_key that is not the project's names a storing
// repository that must exist already: its project is its own, which a key
// does not tell, so there is nothing to create it from.
func (s Service) storing(ctx context.Context, in CreateRequest) (repo.Config, error) {
	c, err := s.findStoring(ctx, in)
	switch {
	case err == nil:
		return c, nil
	case in.DryRun && (errors.Is(err, kernel.ErrNotFound) || errors.Is(err, errNoStoring)):
		return repo.Config{Key: in.Key.Repository, ProjectKey: in.Project}, nil
	case errors.Is(err, errNoStoring):
		return repo.Config{}, apierror.New(http.StatusNotFound,
			"Release Bundles repository "+in.Key.Repository+" not found")
	case errors.Is(err, kernel.ErrNotFound):
		return repo.Config{}, apierror.New(http.StatusNotFound, "Project '"+in.Project+"' does not exist")
	case errors.Is(err, kernel.ErrConflict):
		return repo.Config{}, apierror.New(http.StatusConflict,
			"Repository "+in.Key.Repository+" exists and cannot store this Release Bundle")
	default:
		return repo.Config{}, fmt.Errorf("storing repository %s: %w", in.Key.Repository, err)
	}
}

func (s Service) findStoring(ctx context.Context, in CreateRequest) (repo.Config, error) {
	if in.Key.Repository != repo.StoringRepositoryKey(in.Project) {
		if s.Repositories == nil {
			return repo.Config{}, errNoStoring
		}
		c, err := s.Repositories.Get(ctx, in.Key.Repository)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return repo.Config{}, errNoStoring
		case err != nil:
			return repo.Config{}, err //nolint:wrapcheck // storing names the repository
		case !c.StoresBundlesV2() || (c.Class != repo.Local && c.Class != repo.Federated):
			return repo.Config{}, errNoStoring
		}
		return c, nil
	}
	if in.DryRun {
		return s.Storing.Find(ctx, in.Project) //nolint:wrapcheck // storing names the repository
	}
	return s.Storing.Ensure(ctx, in.Project) //nolint:wrapcheck // as above
}

// fail records the version FAILED with the failure's texts, and returns
// the failure to answer. It announces the start as well as the failure, as
// captured. A version of the key recorded meanwhile answers 409 instead,
// and nothing is written.
func (s Service) fail(ctx context.Context, v model.Version, failure *SourceFailure) error {
	change := events.VersionChange{At: v.Created, Created: v.Created, Draft: v.Draft()}
	v.Status, v.Messages = model.VersionFailed, failure.Messages
	exists := false
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		if err := s.Authority.AllowCurrent(ctx, v.Key, authority.Create); err != nil {
			return err //nolint:wrapcheck // a typed refusal, or the authority's own fault
		}
		v, err := s.inProject(ctx, v)
		if err != nil {
			return err
		}
		if err := s.Store.Versions().Create(ctx, v); err != nil {
			exists = errors.Is(err, kernel.ErrConflict)
			return err //nolint:wrapcheck // named below
		}
		if err := events.EmitVersion(ctx, s.Store, releasesapi.ReleaseBundleV2Started, v, change); err != nil {
			return err //nolint:wrapcheck // names the event
		}
		change.Message = strings.Join(failure.Messages, "; ")
		return events.EmitVersion(ctx, s.Store, releasesapi.ReleaseBundleV2Failed, v, change) //nolint:wrapcheck // as above
	})
	switch {
	case exists:
		return versionExists(v.Key)
	case err != nil:
		return fmt.Errorf("record the failed release bundle %s: %w", v.Key, err)
	}
	return failure
}

// sign prepares the key pair, creating the default one on first use, and
// seals the statement of v. It sets v's key name and the digest of the
// envelope. It must run outside a transaction (Signer.Prepare).
func (s Service) sign(
	ctx context.Context, keyName string, v *model.Version, files []model.VersionFile, sources []Source, filters Filters,
) ([]byte, error) {
	if _, err := s.Signer.Prepare(ctx, keyName); err != nil {
		return nil, err
	}
	envelope, keyID, err := s.Signer.Seal(ctx, keyName, NewStatement(*v, files, sources, filters))
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(envelope)
	v.KeyName, v.ManifestSHA256 = keyID, hex.EncodeToString(sum[:])
	return envelope, nil
}

// record writes the version, its files, its document at path (the signed
// statement, or a draft's unsigned one) and the copy's work item in one
// transaction. The document is stored before any file is copied, so that a
// version still being copied is already fully described; nothing may use
// it until it is COMPLETED.
func (s Service) record(ctx context.Context, v model.Version, files []model.VersionFile, path string, content []byte) error {
	// Marshal cannot fail: the payload holds strings alone.
	payload, _ := json.Marshal(snapshotRequest{Repository: v.Key.Repository, Name: v.Key.Name, Version: v.Key.Version})
	// Only the version's own key answers 409: a conflict of a later write
	// is a fault, and must not read as "already exists".
	exists := false
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		if err := s.Authority.AllowCurrent(ctx, v.Key, authority.Create); err != nil {
			return err //nolint:wrapcheck // a typed refusal, or the authority's own fault
		}
		v, err := s.inProject(ctx, v)
		if err != nil {
			return err
		}
		if err := s.Store.Versions().Create(ctx, v); err != nil {
			exists = errors.Is(err, kernel.ErrConflict)
			return err //nolint:wrapcheck // named below
		}
		if err := s.Store.VersionFiles().Add(ctx, v.Key, files); err != nil {
			return fmt.Errorf("files of release bundle %s: %w", v.Key, err)
		}
		if err := s.Items.Put(ctx, artifactsapi.BundlePut{
			Repository: v.Key.Repository, Path: path, Content: content,
		}); err != nil {
			return fmt.Errorf("statement of release bundle %s: %w", v.Key, err)
		}
		if err := events.EmitVersion(ctx, s.Store, releasesapi.ReleaseBundleV2Started, v, events.VersionChange{
			At: v.Created, Created: v.Created, Draft: v.Draft(),
		}); err != nil {
			return err //nolint:wrapcheck // names the event
		}
		return s.Work.Enqueue(ctx, SnapshotKind, v.Key.String(), payload) //nolint:wrapcheck // the queue names the item
	})
	switch {
	case err == nil:
		return nil
	case exists:
		return versionExists(v.Key)
	default:
		return fmt.Errorf("record release bundle %s: %w", v.Key, err)
	}
}
