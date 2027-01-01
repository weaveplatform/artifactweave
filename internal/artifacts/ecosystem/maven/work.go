package maven

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/layout"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// The kinds of derived work the Maven format queues (decisions 0033 and
// 0036). A key is "<repository key>/<name>": repository keys hold no slash.
const (
	// KindMetadata rebuilds a package's maven-metadata.xml files, its
	// artifact-level one and each snapshot folder's, keyed by
	// groupId:artifactId.
	KindMetadata = "maven.metadata"
	// KindPlugins rebuilds a group's plugin metadata, keyed by groupId.
	KindPlugins = "maven.plugins"
)

// WorkKinds are the kinds the Maven format queues.
func (Handler) WorkKinds() []string { return []string{KindMetadata, KindPlugins, KindSnapshots} }

// Work rebuilds the metadata one item names from the package index as it
// stands now, or applies the package's maxUniqueSnapshots. A
// repository that is gone, or no longer a local repository of the Maven
// group, owes nothing.
func (Handler) Work(ctx context.Context, env format.Env, it work.WorkItem) error {
	key, name, ok := strings.Cut(it.Key, "/")
	if !ok {
		return nil
	}
	c, err := env.Store.Repos().Get(ctx, key)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("maven: repository %s: %w", key, err)
	case !Serves(c.PackageType) || (!derived(c, false) && (c.Class != repo.Remote || it.Kind != KindSnapshots)):
		// The repository changed since the work was asked for.
		return nil
	}
	r, err := readerOf(ctx, env, c)
	if err != nil || r.l == nil {
		return err
	}
	switch it.Kind {
	case KindMetadata:
		return writePackageMetadata(ctx, env, c, r, name)
	case KindPlugins:
		return writePluginMetadata(ctx, env, c, r, name)
	case KindSnapshots:
		return cleanSnapshots(ctx, env, c, r, name)
	}
	return nil
}

// Owed names the work a download of a maven-metadata.xml, or of its
// sidecar, waits for: a snapshot folder's belongs to its package, and any
// other may be its folder's artifact-level or plugin metadata, so it waits
// for both. Waiting for work no one asked for costs one lookup.
func (Handler) Owed(c repo.Config, cached bool, p string) []format.WorkRef {
	if !derived(c, cached) || !IsMetadata(p) {
		return nil
	}
	dir := path.Dir(p)
	if dir == "." {
		return nil
	}
	if IsSnapshotMetadata(p) {
		if name, ok := packageOf(path.Dir(dir)); ok {
			return []format.WorkRef{{Kind: KindMetadata, Key: workKey(c.Key, name)}}
		}
		return nil
	}
	var out []format.WorkRef
	if name, ok := packageOf(dir); ok {
		out = append(out, format.WorkRef{Kind: KindMetadata, Key: workKey(c.Key, name)})
	}
	return append(out, format.WorkRef{Kind: KindPlugins, Key: workKey(c.Key, layout.Org(dir))})
}

// Settles names the work a client's own metadata waits for under deployer,
// where it stands until a version next changes: work still owed for an
// earlier change would replace it. Elsewhere the server's file replaces the
// client's anyway.
func (h Handler) Settles(c repo.Config, cached bool, p string) []format.WorkRef {
	if c.SnapshotVersionBehavior != repo.Deployer || IsSnapshotMetadata(p) {
		return nil
	}
	return h.Owed(c, cached, p)
}

func workKey(repoKey, name string) string { return repoKey + "/" + name }

// packageOf names the package whose artifact-level metadata a folder holds:
// the folder is the artifactId, and its parent, with dots for slashes, the
// groupId, as the Maven and Gradle layouts both place them.
func packageOf(dir string) (string, bool) {
	parent := path.Dir(dir)
	if parent == "." || dir == "." {
		return "", false
	}
	return layout.Org(parent) + ":" + path.Base(dir), true
}

// groupOf names the group whose plugin metadata a plugin POM belongs in: its
// great-grandparent folder, as MavenPluginsMetadataCalculator takes it.
func groupOf(pom string) (string, bool) {
	d := path.Dir(path.Dir(path.Dir(pom)))
	if d == "." || d == "/" {
		return "", false
	}
	return layout.Org(d), true
}

// derived reports whether c's files have derived Maven metadata at all:
// local and federated repositories' own files do, remote caches' do not.
func derived(c repo.Config, cached bool) bool {
	return !cached && Hosted(c)
}

// Hosted reports whether c holds its own deployed files, as a local
// repository does: a federated repository is one too, since 7.x's
// FederatedRepoDescriptor extends LocalRepoDescriptor (research 40), so
// each member computes Maven metadata, snapshot names and cleanup for the
// files it holds as a local repository does.
func Hosted(c repo.Config) bool {
	return c.Class == repo.Local || c.Class == repo.Federated
}

// queued reports whether a client's metadata file, and a plugin POM, queue
// Maven metadata in c: where metadata is derived, except under the deployer
// snapshot behaviour, which keeps the client's own files until a version is
// next deployed or deleted.
func queued(c repo.Config, cached bool) bool {
	return derived(c, cached) && c.SnapshotVersionBehavior != repo.Deployer
}

// queueWrite asks for the metadata a file written at p changes: its
// package's, for a file of a version or for the client's own
// artifact-level metadata, which the run replaces with the server's.
// A version's file queues it under deployer too: JFrog documents that
// "Metadata will not be generated when selecting the Deployer option", but
// 7.184.0 was captured deriving the artifact level there after a deploy, and
// without it a client that writes no metadata of its own finds no version.
// A snapshot folder's metadata from the client is the deploy rules' (#278).
func queueWrite(
	ctx context.Context,
	env format.Env,
	c repo.Config,
	cached bool,
	p string,
	co Coordinates,
	indexed bool,
) error {
	if !derived(c, cached) {
		return nil
	}
	name := co.Package
	if !indexed {
		if !queued(c, cached) || !IsMetadata(p) || IsSnapshotMetadata(p) {
			return nil
		}
		var ok bool
		if name, ok = packageOf(path.Dir(p)); !ok {
			return nil
		}
	}
	return enqueue(ctx, env, KindMetadata, c.Key, name)
}

// queuePlugin asks for the plugin metadata of the group a plugin POM at p
// belongs to; the caller decides whether c owes it.
func queuePlugin(ctx context.Context, env format.Env, c repo.Config, p string) error {
	if !IsPom(p) {
		return nil
	}
	g, ok := groupOf(p)
	if !ok {
		return nil
	}
	return enqueue(ctx, env, KindPlugins, c.Key, g)
}

func enqueue(ctx context.Context, env format.Env, kind, repoKey, name string) error {
	if err := env.Enqueue(ctx, kind, workKey(repoKey, name), nil); err != nil {
		return fmt.Errorf("maven: queue %s of %s: %w", kind, name, err)
	}
	return nil
}

// isPlugin reports a file whose properties mark it a plugin POM.
func isPlugin(props model.Properties) bool {
	return slices.Contains(props[PluginProperty], "true")
}
