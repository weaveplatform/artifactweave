package helm

import (
	"context"
	"fmt"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/pkgindex"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/generic"
)

// Properties the format sets on an indexed chart from its Chart.yaml: the
// keys of Artifactory's Helm package search (6.20 PackageSearchCriteria;
// RTFACT-15566). 7.x still writes appVersion as a property (RTFACT-26509);
// that 7.161 writes these three keys and no other is [I] (#216).
const (
	PropName       = "chart.name"
	PropVersion    = "chart.version"
	PropAppVersion = "chart.appVersion"
)

// KindIndex is the format's derived work (decisions 0033 and 0039): a
// repository's index.yaml, keyed by the repository's key alone, since one
// file lists every chart of the repository. Every write that changes the
// charts of a local or federated repository queues it in the write's own
// transaction, so a burst of deploys coalesces into one item.
const KindIndex = "helm.index"

// IndexPath is where a repository's index.yaml lies: its root alone. An
// index.yaml in any other folder is an ordinary file.
const IndexPath = "index.yaml"

// ProvSuffix makes a chart's path its provenance file's: helm fetches the
// file at the chart's URL plus .prov (Helm's provenance documentation).
const ProvSuffix = ".prov"

// Serves reports whether t is the package type of this format.
func Serves(t repo.PackageType) bool { return t == repo.Helm }

// Handler is the Helm format.
type Handler struct {
	// The generic format's hooks for what Helm leaves alone. Admit adds
	// Enforce Layout to its deploy policy (enforce.go).
	generic.Handler
	IndexChanged func(context.Context, string)
}

// inspection is what Inspect read for a write of a chart-named file.
type inspection struct {
	// sha256 is the content read, so a hook can tell the inspection of its
	// own write from one of other content.
	sha256 string
	// chart is the archive's Chart.yaml, nil when the format cannot index
	// the content.
	chart *Chart
}

// Inspect reads a chart-named file before the write's transaction, so no
// decompression holds the store's write lock. Other content needs no
// reading.
func (Handler) Inspect(
	ctx context.Context,
	env format.Env,
	_ repo.Config,
	w format.Write,
) (any, error) {
	if w.Checksums.SHA256 == "" || !IsChartPath(w.Path) {
		return nil, nil //nolint:nilnil // nothing to read is no failure
	}
	c, err := ReadStored(ctx, env.Blobs, w.Checksums.SHA256)
	if err != nil {
		return nil, err
	}
	return &inspection{sha256: w.Checksums.SHA256, chart: c}, nil
}

// chartOf is the chart the file it holds: the inspection of the write that
// stored it when there was one of this content, or else a read of the
// content, as a restore needs. Nil when it holds none.
func chartOf(ctx context.Context, env format.Env, it model.Item) (*Chart, error) {
	if it.Folder || !IsChartPath(it.FullPath()) {
		return nil, nil //nolint:nilnil // no chart is no failure
	}
	if in, ok := env.Inspection.(*inspection); ok && in.sha256 == it.Actual.SHA256 {
		return in.chart, nil
	}
	return ReadStored(ctx, env.Blobs, it.Actual.SHA256)
}

// Deployed indexes a chart as a file of its version, and takes a file that
// no longer holds a chart, or holds another, out of the version it was
// one of. A chart anywhere in the repository is indexed (RTFACT-25956). It
// queues the repository's index.yaml when the charts changed, and when a
// client stored the root index.yaml, which the next run replaces
// (RTFACT-18128).
func (h Handler) Deployed(ctx context.Context, env format.Env, c repo.Config, it model.Item) error {
	if it.Cached != pkgindex.Stored(c).Cached {
		return nil
	}
	ch, err := chartOf(ctx, env, it)
	if err != nil {
		return err
	}
	changed := ch != nil
	if ch != nil {
		err = index(ctx, env, c, it, ch)
	} else {
		changed, err = unindex(ctx, env, it)
	}
	if err != nil {
		return err
	}
	if changed || it.FullPath() == IndexPath {
		return h.queueIndex(ctx, env, c, it.Cached)
	}
	return nil
}

// Deleting runs before a file is removed. The item service drops a chart's
// version link with it and prunes a version left without files; a version
// that keeps another archive takes that one's Chart.yaml when the newest
// goes (handOver). A chart's delete, or a client's delete of the root
// index.yaml, queues the repository's index.yaml.
func (h Handler) Deleting(ctx context.Context, env format.Env, c repo.Config, it model.Item) error {
	if it.Folder || it.Cached != pkgindex.Stored(c).Cached {
		return nil
	}
	if it.FullPath() == IndexPath {
		return h.queueIndex(ctx, env, c, it.Cached)
	}
	pv, ok, err := pkgindex.VersionOf(ctx, env.Store, it.ID)
	if err != nil || !ok {
		return err //nolint:wrapcheck // pkgindex wraps its own
	}
	if err := handOver(ctx, env, pv, it); err != nil {
		return err
	}
	return h.queueIndex(ctx, env, c, it.Cached)
}

// ArchiveDeleted refreshes index.yaml for an archived version. A single
// chart can leave another chart at the same coordinates, so its handover
// runs in the reindex worker with access to the surviving chart archives.
func (h Handler) ArchiveDeleted(ctx context.Context, env format.Env, c repo.Config, files []model.Item, wholeVersion bool) error {
	for _, file := range files {
		if !IsChartPath(file.FullPath()) || !derives(c, file.Cached) {
			continue
		}
		if wholeVersion {
			return h.queueIndex(ctx, env, c, file.Cached)
		}
		if err := env.ReindexArchive(ctx); err != nil {
			return fmt.Errorf("helm: enqueue archive reindex: %w", err)
		}
		if h.IndexChanged != nil {
			env.Store.AfterCommit(ctx, func() { h.committedIndex(c.Key) })
		}
		return nil
	}
	return nil
}

// Sidecars names a chart's provenance file, <chart>.prov beside it, which
// the item service keeps with the chart (decision 0039). Any other file
// owns none.
func (Handler) Sidecars(_ repo.Config, p string) []string {
	if !IsChartPath(p) {
		return nil
	}
	return []string{p + ProvSuffix}
}

// derives reports whether c's files have a derived index.yaml: a local or
// federated repository's own files do. A remote repository's cache does
// not; its index.yaml is the remote's, which P9 serves.
func derives(c repo.Config, cached bool) bool {
	return !cached && (c.Class == repo.Local || c.Class == repo.Federated)
}

// queueIndex asks for c's index.yaml in the current transaction.
func (h Handler) queueIndex(ctx context.Context, env format.Env, c repo.Config, cached bool) error {
	if !derives(c, cached) {
		return nil
	}
	if err := env.Enqueue(ctx, KindIndex, c.Key, nil); err != nil {
		return err //nolint:wrapcheck // the queue names its own
	}
	if h.IndexChanged != nil {
		env.Store.AfterCommit(ctx, func() { h.committedIndex(c.Key) })
	}
	return nil
}

// WorkKinds are the kinds the Helm format queues.
func (Handler) WorkKinds() []string { return []string{KindIndex} }

// Owed names the work a read of the root index.yaml of a local or federated
// repository waits for, so a client never reads an index that lags a
// completed write.
func (Handler) Owed(c repo.Config, cached bool, p string) []format.WorkRef {
	if !derives(c, cached) || p != IndexPath {
		return nil
	}
	return []format.WorkRef{{Kind: format.KindArchiveReindex, Key: c.Key}, {Kind: KindIndex, Key: c.Key}}
}

// A hook context carries a transaction that has already committed. Use a fresh,
// bounded context so the notification can safely read every store.
//
//nolint:contextcheck // retaining a committed transaction context is unsafe
func (h Handler) committedIndex(key string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	h.IndexChanged(ctx, key)
}
