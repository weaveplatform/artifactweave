package maven

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/layout"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/generic"
)

// Serves reports the package types of Artifactory's Maven group that
// artifactweave serves. p2, which Artifactory also counts, is only ever a
// remote or virtual repository.
func Serves(t repo.PackageType) bool {
	switch t {
	case repo.Maven, repo.Gradle, repo.Ivy, repo.SBT:
		return true
	}
	return false
}

// Handler is the Maven format: its deploy rules (admit.go) and snapshot
// naming (snapshot.go), its download policy and version tokens (policy.go,
// resolve.go), the package index, and maven-metadata.xml derived through
// the work queue (work.go, #279).
type Handler struct {
	// The generic format's hooks, which Admit's own checks replace.
	generic.Handler
}

// Deployed indexes a file stored in a version: the version is synced with
// the tree, so its date and files are what a reindex would read. It queues
// the package's metadata, whose run rebuilds the group's plugin metadata
// too, and a plugin POM queues its group's plugin metadata of its own, which
// a read of that file waits for. Under deployer the package's run leaves
// the plugin metadata alone, so every POM queues it. A snapshot build in a repository with
// maxUniqueSnapshots marks the package for its cleanup.
func (Handler) Deployed(ctx context.Context, env format.Env, c repo.Config, it model.Item) error {
	if it.Folder {
		return nil
	}
	r, err := readerOf(ctx, env, c)
	if err != nil {
		return err
	}
	co, ok := r.read(it.FullPath())
	if ok {
		if err := syncVersion(ctx, env, c, r, it.Cached, co); err != nil {
			return err
		}
	}
	if err := queueWrite(ctx, env, c, it.Cached, it.FullPath(), co, ok); err != nil {
		return err
	}
	if err := queueCleanup(ctx, env, c, r, it, co, ok); err != nil {
		return err
	}
	if derived(c, it.Cached) && c.SnapshotVersionBehavior == repo.Deployer {
		// Marked or not: a redeploy may have made a plugin's POM another's.
		return queuePlugin(ctx, env, c, it.FullPath())
	}
	return queueMarked(ctx, env, c, it, queued(c, it.Cached))
}

// ArchiveDeleting queues metadata updates without parsing a surviving POM
// inside the archive transaction.
func (h Handler) ArchiveDeleting(ctx context.Context, env format.Env, c repo.Config, it model.Item) error {
	if err := h.Deleting(ctx, env, c, it); err != nil {
		return err
	}
	if !derived(c, it.Cached) {
		return nil
	}
	r, err := readerOf(ctx, env, c)
	if err != nil {
		return err
	}
	if co, ok := r.read(it.FullPath()); ok {
		return enqueue(ctx, env, KindMetadata, c.Key, co.Package)
	}
	return nil
}

// ArchiveDeleted lets the worker refresh the version's surviving POM and date.
func (Handler) ArchiveDeleted(ctx context.Context, env format.Env, c repo.Config, files []model.Item, wholeVersion bool) error {
	if wholeVersion {
		return nil
	}
	r, err := readerOf(ctx, env, c)
	if err != nil {
		return err
	}
	for _, file := range files {
		if _, ok := r.read(file.FullPath()); ok {
			return env.ReindexArchive(ctx) //nolint:wrapcheck // the archive service names its own work
		}
	}
	return nil
}

// Deleting runs before a file is removed. The item service drops the file's
// version link with it; Deleted settles the rest. A plugin POM, whose mark
// goes with it, queues its group's plugin metadata here, under deployer
// too, as a delete there recalculates.
func (Handler) Deleting(ctx context.Context, env format.Env, c repo.Config, it model.Item) error {
	if it.Folder {
		return nil
	}
	return queueMarked(ctx, env, c, it, derived(c, it.Cached))
}

// queueMarked queues the plugin metadata of the group of a POM marked as a
// plugin, when owed says c owes it.
func queueMarked(
	ctx context.Context,
	env format.Env,
	c repo.Config,
	it model.Item,
	owed bool,
) error {
	if !IsPom(it.Name) || !owed {
		return nil
	}
	props, err := env.Store.Items().Properties(ctx, it.ID)
	if err != nil {
		return fmt.Errorf("maven: properties of %s: %w", it.FullPath(), err)
	}
	if !isPlugin(props) {
		return nil
	}
	return queuePlugin(ctx, env, c, it.FullPath())
}

// Annotated queues a group's plugin metadata when a POM in it gains or
// loses PluginProperty, by a deploy's properties or later.
func (Handler) Annotated(
	ctx context.Context,
	env format.Env,
	c repo.Config,
	it model.Item,
	a format.Annotation,
) error {
	_, set := a.Set[PluginProperty]
	if it.Folder || !queued(c, it.Cached) || !set && !slices.Contains(a.Removed, PluginProperty) {
		return nil
	}
	return queuePlugin(ctx, env, c, it.FullPath())
}

// Deleted syncs every version a removal touched with the tree: a version
// that kept files may have lost its earliest, which dates it. It queues
// each touched package's metadata, under deployer as well: JFrog says a
// deployer repository's metadata is recalculated when other files are
// deleted (RTFACT-26651), and 7.27.3 fixed that recalculation emptying it
// (RTFACT-26126). Deleting a maven-metadata.xml touches no version, so
// the client's file is not written back.
func (Handler) Deleted(
	ctx context.Context,
	env format.Env,
	c repo.Config,
	removed []model.Item,
) error {
	r, err := readerOf(ctx, env, c)
	if err != nil {
		return err
	}
	touched := map[string]Coordinates{}
	cached := false
	for _, it := range removed {
		if it.Folder {
			continue
		}
		if co, ok := r.read(it.FullPath()); ok {
			touched[co.Package+" "+co.Version] = co
			cached = it.Cached
		}
	}
	// In key order, so the index changes the same way on every store.
	for _, k := range slices.Sorted(maps.Keys(touched)) {
		co := touched[k]
		if err := syncVersion(ctx, env, c, r, cached, co); err != nil {
			return err
		}
		if !derived(c, cached) {
			continue
		}
		if err := enqueue(ctx, env, KindMetadata, c.Key, co.Package); err != nil {
			return err
		}
	}
	return nil
}

// Reindex rebuilds the repository's package index from its tree, in one
// transaction.
func (Handler) Reindex(ctx context.Context, env format.Env, c repo.Config) error {
	r, err := readerOf(ctx, env, c)
	if err != nil {
		return err
	}
	return reindex(ctx, env, c, r)
}

// Classify reports maven-metadata.xml as derived, since #279 writes it
// from the index and a replica recomputes it, except under deployer, where
// a client's own file stands until a version next changes; a
// non-unique snapshot and a Nexus index file as metadata, since a later
// deploy changes them under the same path; and every other file as unique.
func (Handler) Classify(c repo.Config, p string) format.Class {
	switch {
	case IsMetadata(p) && c.SnapshotVersionBehavior == repo.Deployer:
		return format.ClassMetadata
	case IsMetadata(p):
		return format.ClassDerived
	case IsNonUniqueSnapshot(p), IsIndex(p):
		return format.ClassMetadata
	}
	return format.ClassUnique
}

// reader reads coordinates through a repository's layout. Without one it
// reads none.
type reader struct{ l *layout.Layout }

func (r reader) read(p string) (Coordinates, bool) {
	if r.l == nil {
		return Coordinates{}, false
	}
	return Read(r.l, p)
}

// readerOf reads through c's layout. Repositories created without one have
// their package type's create layout, as Artifactory's REST API gives them
// (repo.Defaults): sbt-default for sbt, ivy-default for Ivy and
// maven-2-default for Maven and Gradle; maven-2-default also stands in for a
// configuration that names none. A layout that is not defined, or does not
// compile, reads no path, so the repository keeps no index, as the layout
// searches skip it; only a failure to read the descriptor fails the write.
func readerOf(ctx context.Context, env format.Env, c repo.Config) (reader, error) {
	name := cmp.Or(c.RepoLayoutRef, repo.LayoutMaven2)
	l, err := env.Layouts.Layout(ctx, name)
	switch {
	case errors.Is(err, layout.ErrPattern):
		return reader{}, nil
	case err != nil:
		return reader{}, fmt.Errorf("maven: layout of %s: %w", c.Key, err)
	}
	return reader{l}, nil
}
