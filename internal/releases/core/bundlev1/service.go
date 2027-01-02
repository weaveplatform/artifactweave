package bundlev1

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/events"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// ListPage is how many versions one list answer holds: Distribution's
// start_pos has no size beside it, so the window is fixed.
const ListPage = kernel.DefaultLimit

// queryName is the pattern the spec gives query_name.
var queryName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.:-]{1,31}$`)

// Metrics observes committed transitions of source bundle versions.
type Metrics interface {
	Created(context.Context, model.BundleSpec, int, bool)
	Signed(context.Context, []model.BundleArtifact)
	Deleted(context.Context)
}

// Service creates, updates, reads, lists and deletes release bundle v1
// versions (decision 0023, "Bundles" and "States"). Callers authorise
// before calling it; it resolves queries as the principal in ctx.
type Service struct {
	Metrics Metrics
	Store   port.Store
	// Queries resolves the creation spec's AQL as the caller.
	Queries artifactsapi.BundleQueries
	// Now is the clock; time.Now when nil.
	Now func() time.Time
	// Keys, Repositories and Work are what signing needs (CanSign): the
	// default bundle signing key, the storing repository's configuration
	// and the queue the store work item joins.
	Keys         BundleSigner
	Repositories RepositoryReader
	Work         Enqueuer
	// Items removes a deleted signed source version's folder from its
	// storing repository (RemoveStored). Every delete passes through
	// Delete or DeleteAll, so without it the folder outlives the record
	// and nothing can list or remove it again.
	Items artifactsapi.BundleItems
	// ExportDir is the export directory (Exporter.Dir). A deleted
	// version's export record goes with its row; its archive is removed
	// from here once the delete commits, so no archive outlives the record
	// that names it. Empty leaves archives alone.
	ExportDir string
}

// Content is what a create or update sets: everything but the name and
// version, which the create body or the update path names.
type Content struct {
	ProjectKey        string
	SigningKeyAlias   string
	Description       string
	Notes             model.ReleaseNotes
	StoringRepository string
	Spec              model.BundleSpec
	// SourceArtifactoryID is the deprecated spec field, kept as sent.
	SourceArtifactoryID string
	// DryRun resolves the version and returns it without storing it.
	DryRun bool
	// Sign signs the version as Sign does, in the transaction that stores
	// it, with Passphrase as Sign's passphrase; a dry run signs nothing.
	Sign       bool
	Passphrase string
}

// Version is a version with its frozen artifact list.
type Version struct {
	Bundle    model.ReleaseBundle
	Artifacts []model.BundleArtifact
}

// ErrSigned is the refusal to change a version that is no longer OPEN.
var ErrSigned = invalidf("the version is already signed")

func (s Service) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

// validate checks c's spec, as the client sent it, before anything is read.
func validate(spec model.BundleSpec) error {
	if len(spec.Queries) == 0 {
		return invalidf("spec.queries must hold at least one query")
	}
	for i, q := range spec.Queries {
		if q.AQL == "" {
			return invalidf("query %d has no aql", i+1)
		}
		if q.Name != "" && !queryName.MatchString(q.Name) {
			return invalidf("query_name %q must be 2 to 32 characters, a letter followed by letters, "+
				"digits or any of _-.: ", q.Name)
		}
		for _, p := range q.AddedProps {
			if p.Key == "" {
				return invalidf("query %d adds a property without a key", i+1)
			}
		}
		if _, err := compileMappings(q.Mappings); err != nil {
			return err
		}
	}
	return nil
}

// resolve runs every query of spec as the caller and assembles the frozen
// list. It opens no transaction, so a slow query holds no write lock (rule
// 11). A query that selects nothing is kernel.ErrInvalid.
func (s Service) resolve(ctx context.Context, spec model.BundleSpec) ([]model.BundleArtifact, error) {
	resolved := make([][]artifactsapi.BundleItem, len(spec.Queries))
	for i, q := range spec.Queries {
		items, err := s.Queries.Resolve(ctx, q.AQL)
		if err != nil {
			return nil, queryError(i, err)
		}
		if len(items) == 0 {
			return nil, invalidf("query %d selects no artifacts", i+1)
		}
		resolved[i] = items
	}
	return Assemble(spec, resolved)
}

func checkProject(ctx context.Context, owner, requested string) error {
	p, _ := kernel.FromContext(ctx)
	if project := accessapi.ProjectScopeOf(p).Key; project != "" && project != owner {
		return kernel.ErrForbidden
	}
	if requested != "" && requested != owner {
		return invalidf("spec.project_key does not match the version's project")
	}
	return nil
}

// Create resolves c's queries as the caller and stores name/version OPEN,
// created now by the caller, or, on a dry run, returns it unstored. An
// empty name or version or an invalid spec is kernel.ErrInvalid, and an
// existing version kernel.ErrConflict, both before any query runs.
func (s Service) Create(ctx context.Context, name, version, projectKey string, c Content) (Version, error) {
	if name == "" || version == "" {
		return Version{}, invalidf("a release bundle needs a name and a version")
	}
	if err := validate(c.Spec); err != nil {
		return Version{}, err
	}
	if projectKey == "" {
		projectKey = c.ProjectKey
	}
	if err := checkProject(ctx, projectKey, c.ProjectKey); err != nil {
		return Version{}, err
	}
	switch _, err := s.Store.Bundles().Get(ctx, name, version); {
	case err == nil:
		return Version{}, fmt.Errorf("release bundle %s/%s already exists: %w", name, version, kernel.ErrConflict)
	case !errors.Is(err, kernel.ErrNotFound):
		return Version{}, err //nolint:wrapcheck // a store error
	}
	artifacts, err := s.resolve(ctx, c.Spec)
	if err != nil {
		return Version{}, err
	}
	caller, _ := kernel.FromContext(ctx)
	b := model.ReleaseBundle{
		Name: name, Version: version, Description: c.Description, Notes: c.Notes,
		StoringRepository: c.StoringRepository, State: model.BundleOpen, Spec: c.Spec,
		ProjectKey: projectKey, Origin: model.BundleSource,
		Created: s.now().UTC().Truncate(time.Microsecond), CreatedBy: caller.Name,
		SourceArtifactoryID: c.SourceArtifactoryID,
	}
	if c.DryRun {
		return Version{Bundle: b, Artifacts: owned(b, artifacts)}, nil
	}
	if c.Sign {
		if err := s.seal(ctx, &b, artifacts, c.SigningKeyAlias, c.Passphrase); err != nil {
			return Version{}, err
		}
	}
	if err := s.Store.Tx(ctx, func(ctx context.Context) error {
		if s.Metrics != nil {
			if err := s.Store.Bundles().LockName(ctx, name); err != nil {
				return err //nolint:wrapcheck // a store error
			}
			hasSource, err := s.Store.Bundles().HasSourceVersion(ctx, name)
			if err != nil {
				return err //nolint:wrapcheck // a store error
			}
			s.Store.AfterCommit(ctx, func() { s.Metrics.Created(ctx, b.Spec, len(artifacts), !hasSource) })
		}
		if err := s.Store.Bundles().Create(ctx, b, artifacts); err != nil {
			return err //nolint:wrapcheck // a store sentinel
		}
		if err := events.EmitBundle(ctx, s.Store, releasesapi.ReleaseBundleCreated, b, b.Created); err != nil {
			return err //nolint:wrapcheck // Emit names the topic
		}
		if !c.Sign {
			return nil
		}
		if err := events.EmitBundle(ctx, s.Store, releasesapi.ReleaseBundleSigned, b, b.SignedAt); err != nil {
			return err //nolint:wrapcheck // Emit names the topic
		}
		s.countSigned(ctx, artifacts)
		return s.enqueueStore(ctx, name, version)
	}); err != nil {
		return Version{}, err //nolint:wrapcheck // a store sentinel
	}
	return Version{Bundle: b, Artifacts: owned(b, artifacts)}, nil
}

// Update re-resolves c's queries as the caller and replaces an OPEN
// version's content and artifact list, keeping its creation fields; a dry
// run returns the result unstored. An unknown version is
// kernel.ErrNotFound and one no longer OPEN is ErrSigned, both before any
// query runs.
func (s Service) Update(ctx context.Context, name, version string, c Content) (Version, error) {
	if err := validate(c.Spec); err != nil {
		return Version{}, err
	}
	cur, err := s.Store.Bundles().Get(ctx, name, version)
	if err != nil {
		return Version{}, err //nolint:wrapcheck // a store sentinel
	}
	if !cur.State.Editable() {
		return Version{}, ErrSigned
	}
	if err := checkProject(ctx, cur.ProjectKey, c.ProjectKey); err != nil {
		return Version{}, err
	}
	artifacts, err := s.resolve(ctx, c.Spec)
	if err != nil {
		return Version{}, err
	}
	next := func(cur model.ReleaseBundle) model.ReleaseBundle {
		cur.Description, cur.Notes, cur.StoringRepository = c.Description, c.Notes, c.StoringRepository
		cur.Spec, cur.SourceArtifactoryID = c.Spec, c.SourceArtifactoryID
		return cur
	}
	if c.DryRun {
		b := next(cur)
		return Version{Bundle: b, Artifacts: owned(b, artifacts)}, nil
	}
	// The signature covers only what next sets from c and the fields an
	// OPEN version never changes, so it is made before the transaction and
	// holds for whatever the locked read returns.
	var signed model.ReleaseBundle
	if c.Sign {
		signed = next(cur)
		if err := s.seal(ctx, &signed, artifacts, c.SigningKeyAlias, c.Passphrase); err != nil {
			return Version{}, err
		}
	}
	owner := cur.ProjectKey
	var b model.ReleaseBundle
	err = s.Store.Tx(ctx, func(ctx context.Context) error {
		// Signing may have happened while the queries ran. The lock keeps
		// it from committing between this check and the write, which
		// would otherwise put the signed version back to OPEN.
		cur, err := s.Store.Bundles().GetForUpdate(ctx, name, version)
		if err != nil {
			return err //nolint:wrapcheck // a store sentinel
		}
		if !cur.State.Editable() {
			return ErrSigned
		}
		// A delete and re-create can put a different project's version at this key.
		if cur.ProjectKey != owner {
			return kernel.ErrConflict
		}
		b = next(cur)
		// The list is replaced while the version is still OPEN, which the
		// store requires.
		if err := s.Store.Bundles().ReplaceArtifacts(ctx, name, version, artifacts); err != nil {
			return err //nolint:wrapcheck // a store sentinel
		}
		if c.Sign {
			sealed(&b, signed)
		}
		if err := s.Store.Bundles().Update(ctx, b); err != nil {
			return err //nolint:wrapcheck // a store sentinel
		}
		if !c.Sign {
			return nil
		}
		if err := events.EmitBundle(ctx, s.Store, releasesapi.ReleaseBundleSigned, b, b.SignedAt); err != nil {
			return err //nolint:wrapcheck // Emit names the topic
		}
		s.countSigned(ctx, artifacts)
		return s.enqueueStore(ctx, name, version)
	})
	if err != nil {
		return Version{}, err //nolint:wrapcheck // a store sentinel or ErrSigned
	}
	return Version{Bundle: b, Artifacts: owned(b, artifacts)}, nil
}

// owned sets each artifact's bundle fields to b's, as the store returns them.
func owned(b model.ReleaseBundle, artifacts []model.BundleArtifact) []model.BundleArtifact {
	for i := range artifacts {
		artifacts[i].BundleName, artifacts[i].BundleVersion = b.Name, b.Version
	}
	return artifacts
}

// read returns b with its artifact list, read in one transaction.
func (s Service) read(ctx context.Context, get func(context.Context) (model.ReleaseBundle, error)) (Version, error) {
	var v Version
	err := s.Store.ReadTx(ctx, func(ctx context.Context) error {
		b, err := get(ctx)
		if err != nil {
			return err
		}
		artifacts, err := s.Store.Bundles().Artifacts(ctx, b.Name, b.Version)
		v = Version{Bundle: b, Artifacts: artifacts}
		return err //nolint:wrapcheck // a store sentinel
	})
	return v, err //nolint:wrapcheck // a store sentinel
}

// Get returns one version; kernel.ErrNotFound when it does not exist.
func (s Service) Get(ctx context.Context, name, version string) (Version, error) {
	return s.read(ctx, func(ctx context.Context) (model.ReleaseBundle, error) {
		return s.Store.Bundles().Get(ctx, name, version) //nolint:wrapcheck // a store sentinel
	})
}

// Latest returns name's newest version; kernel.ErrNotFound when name has
// none.
func (s Service) Latest(ctx context.Context, name string) (Version, error) {
	return s.read(ctx, func(ctx context.Context) (model.ReleaseBundle, error) {
		return s.Store.Bundles().Latest(ctx, name) //nolint:wrapcheck // a store sentinel
	})
}

// List returns ListPage versions of every bundle from offset on, newest
// first, and whether more follow.
func (s Service) List(ctx context.Context, offset int) ([]model.ReleaseBundle, bool, error) {
	return s.Store.Bundles().List(ctx, port.BundleFilter{}, port.BundlePage{Offset: offset, Limit: ListPage}) //nolint:wrapcheck // a store sentinel
}

// ListByName returns ListPage of name's versions from offset on, newest
// first, and whether more follow; kernel.ErrNotFound when name has no
// version.
func (s Service) ListByName(ctx context.Context, name string, offset int) ([]model.ReleaseBundle, bool, error) {
	page, more, err := s.Store.Bundles().List(ctx, port.BundleFilter{Name: name},
		port.BundlePage{Offset: offset, Limit: ListPage})
	if err != nil {
		return nil, false, err //nolint:wrapcheck // a store sentinel
	}
	if len(page) == 0 {
		// An empty page is a 404 only when the name has no version at all,
		// not when start_pos is past the end of an existing bundle's list.
		if _, err := s.Store.Bundles().Latest(ctx, name); err != nil {
			return nil, false, err //nolint:wrapcheck // a store sentinel
		}
	}
	return page, more, nil
}

// guardKept refuses, with ErrKept, to delete a version marked keep while
// retention is enabled; with retention disabled keep marks are not
// enforced, as JFrog's retention service documents. An unknown version is
// kernel.ErrNotFound.
func (s Service) guardKept(ctx context.Context, name, version string) error {
	kept, err := s.Store.Bundles().Kept(ctx, name, version)
	if err != nil || !kept {
		return err //nolint:wrapcheck // a store sentinel
	}
	cfg, err := s.Store.Bundles().RetentionConfig(ctx)
	if err != nil {
		return err //nolint:wrapcheck // a store sentinel
	}
	if cfg.Enabled {
		return fmt.Errorf("release bundle %s/%s: %w", name, version, ErrKept)
	}
	return nil
}

// Delete removes one version with its artifact list, keep mark and export
// and, for a signed source version, its folder in its storing repository
// (RemoveStored, with Items): deleting a version from Distribution removes
// its stored copy in Artifactory's release-bundles repository too
// (decision 0023, "Sign and store"). Its artifacts stay in their
// repositories and edges keep their copies. A version marked keep is
// refused with ErrKept while retention is enabled. archive=true archives the
// version instead (archiveOne). It joins the transaction ctx carries, so the
// bundle view's and retention's deletes take this path.
func (s Service) Delete(ctx context.Context, name, version string, archive bool) error {
	return s.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the store sentinels pass through
		if err := s.lockName(ctx, name); err != nil {
			return err
		}
		if archive {
			return s.archiveOne(ctx, name, version)
		}
		return s.deleteOne(ctx, name, version)
	})
}

// archiveOne marks a version archived and keeps its record and its stored
// folder, as the Distribution 1.x REST API documented archive=true ("deletes
// or archives"; the source copy is deleted only when the flag is false) [D,
// 1.x]. 7.x says only "whether to archive instead of permanently delete", so
// carrying the 1.x effect forward is [I]. Archiving removes nothing, so the
// keep guard does not apply, and an archived version stays readable and
// distributable [I]. A later delete without the flag removes it for good.
func (s Service) archiveOne(ctx context.Context, name, version string) error {
	b, err := s.Store.Bundles().GetForUpdate(ctx, name, version)
	if err != nil || b.Archived {
		return err //nolint:wrapcheck // a store sentinel
	}
	b.Archived = true
	return s.Store.Bundles().Update(ctx, b) //nolint:wrapcheck // a store sentinel
}

func (s Service) lockName(ctx context.Context, name string) error {
	if s.Metrics == nil {
		return nil
	}
	return s.Store.Bundles().LockName(ctx, name) //nolint:wrapcheck // a store error
}

// archiveAll archives every version of name; archiving deletes nothing, so the
// versions stay listed and the window moves by offset.
func (s Service) archiveAll(ctx context.Context, name string) error {
	found := 0
	for page := (port.BundlePage{Limit: kernel.MaxLimit}); ; page.Offset += page.Limit {
		list, more, err := s.Store.Bundles().List(ctx, port.BundleFilter{Name: name}, page)
		if err != nil {
			return err //nolint:wrapcheck // a store sentinel
		}
		for _, b := range list {
			if err := s.archiveOne(ctx, b.Name, b.Version); err != nil {
				return err
			}
		}
		found += len(list)
		if !more {
			break
		}
	}
	if found == 0 {
		return fmt.Errorf("release bundle %s: %w", name, kernel.ErrNotFound)
	}
	return nil
}

// deleteOne is Delete inside ctx's transaction.
func (s Service) deleteOne(ctx context.Context, name, version string) error {
	if err := s.guardKept(ctx, name, version); err != nil {
		return err
	}
	// Under the version's lock, which each store batch takes: a batch that
	// committed after the folder went would leave copies no record names.
	// The deleted event names the version as it was when it went.
	b, err := s.Store.Bundles().GetForUpdate(ctx, name, version)
	if err != nil {
		return err //nolint:wrapcheck // a store sentinel
	}
	if s.Items != nil {
		if err := RemoveStored(ctx, s.Items, b); err != nil {
			return err
		}
	}
	if err := s.Store.Bundles().Delete(ctx, name, version); err != nil {
		return err //nolint:wrapcheck // a store sentinel
	}
	if s.ExportDir != "" {
		// After the commit, not in the transaction: a delete that rolls
		// back keeps a COMPLETED export whose archive must still be there.
		// The file may never have been written, so its absence is fine.
		file := filepath.Join(s.ExportDir, ExportFile(name, version))
		s.Store.AfterCommit(ctx, func() { _ = os.Remove(file) })
	}
	if s.Metrics != nil && b.Origin == model.BundleSource {
		s.Store.AfterCommit(ctx, func() { s.Metrics.Deleted(ctx) })
	}
	return events.EmitBundle(ctx, s.Store, releasesapi.ReleaseBundleDeleted, b, s.now()) //nolint:wrapcheck // Emit names the topic
}

// DeleteAll removes every version of name as Delete removes one, in one
// transaction; kernel.ErrNotFound when name has no version, and ErrKept,
// deleting none, when retention is enabled and one is marked keep.
// archive=true archives every version as Delete archives one, in one
// transaction, with the same kernel.ErrNotFound when name has none.
func (s Service) DeleteAll(ctx context.Context, name string, archive bool) error {
	return s.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the store sentinels pass through
		if err := s.lockName(ctx, name); err != nil {
			return err
		}
		if archive {
			return s.archiveAll(ctx, name)
		}
		bs := s.Store.Bundles()
		deleted := 0
		for {
			// Deleting shifts the next versions to the front, so every pass
			// reads the first window.
			page, more, err := bs.List(ctx, port.BundleFilter{Name: name}, port.BundlePage{})
			if err != nil {
				return err //nolint:wrapcheck // a store sentinel
			}
			for _, b := range page {
				if err := s.deleteOne(ctx, b.Name, b.Version); err != nil {
					return err
				}
			}
			deleted += len(page)
			if !more {
				break
			}
		}
		if deleted == 0 {
			return fmt.Errorf("release bundle %s: %w", name, kernel.ErrNotFound)
		}
		return nil
	})
}
