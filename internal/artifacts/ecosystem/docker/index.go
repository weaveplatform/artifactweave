package docker

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/pkgindex"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// pageSize is how many rows each read of a folder or a repository's
// packages asks for.
const pageSize = 200

// imageFolder splits the parent path of a file into its image and the
// folder directly below the image that holds it. A file at the repository
// root or in a top-level folder belongs to no image.
func imageFolder(it model.Item) (name, folder string, ok bool) {
	if it.Folder {
		return "", "", false
	}
	i := strings.LastIndexByte(it.Path, '/')
	if i <= 0 || i == len(it.Path)-1 {
		return "", "", false
	}
	return it.Path[:i], it.Path[i+1:], true
}

func isManifest(file string) bool { return file == ManifestFile || file == ListManifestFile }

// PushTime is when a stored manifest was last written, its tag's place in
// the order of decision 0018: a later push of a different manifest
// replaces the file and so moves the tag to the newest place. A move keeps
// the time; a copy is a push at its target.
func PushTime(m model.Item) time.Time {
	if m.Modified.IsZero() {
		return m.Created
	}
	return m.Modified
}

// manifestQuery finds the manifest files of the image name stored at ref,
// each in a folder directly below the image (decision 0031), narrowed by
// more criteria.
func manifestQuery(ref aql.RepoRef, name string, more ...aql.Node) *aql.Query {
	criteria := make(aql.And, 0, 5+len(more))
	criteria = append(criteria,
		aql.RepoSet{Refs: []aql.RepoRef{ref}},
		&aql.FieldCriterion{Field: aql.FieldType, Op: aql.OpEq, Text: "file"},
		aql.Or{
			&aql.FieldCriterion{Field: aql.FieldName, Op: aql.OpEq, Text: ManifestFile},
			&aql.FieldCriterion{Field: aql.FieldName, Op: aql.OpEq, Text: ListManifestFile},
		},
		&aql.FieldCriterion{Field: aql.FieldPath, Op: aql.OpMatch, Text: name + "/*"},
		&aql.FieldCriterion{
			Field: aql.FieldDepth, Op: aql.OpEq, Number: int64(strings.Count(name, "/") + 3),
		},
	)
	return &aql.Query{Criteria: append(criteria, more...)}
}

// firstManifest returns the earliest manifest of the image name among the
// items c's index reads (pkgindex.Stored); ok is false when there is none.
func firstManifest(
	ctx context.Context,
	items port.ItemStore,
	c repo.Config,
	name string,
) (model.Item, bool, error) {
	q := manifestQuery(pkgindex.Stored(c), name)
	q.Sort = &aql.Sort{Fields: []aql.Field{aql.FieldCreated}}
	q.Limit, q.HasLimit = 1, true
	hits, err := items.Search(ctx, q, aql.Options{})
	if err != nil {
		return model.Item{}, false, fmt.Errorf("docker: manifests of %s: %w", name, err)
	}
	if len(hits) == 0 {
		return model.Item{}, false, nil
	}
	return hits[0].Item, true, nil
}

// FolderManifest returns the manifest file in the image folder dir; ok is
// false when the folder holds none, and so is no tag.
func FolderManifest(
	ctx context.Context,
	items port.ItemStore,
	repoKey string,
	cached bool,
	dir string,
) (model.Item, bool, error) {
	for _, file := range []string{ManifestFile, ListManifestFile} {
		it, err := items.Get(ctx, repoKey, cached, dir+"/"+file)
		switch {
		case err == nil && !it.Folder:
			return it, true, nil
		case err != nil && !errors.Is(err, kernel.ErrNotFound):
			return model.Item{}, false, fmt.Errorf("docker: get %s/%s: %w", dir, file, err)
		}
	}
	return model.Item{}, false, nil
}

// ensurePackage returns the image's package, creating it when absent with
// the time of the image's earliest manifest, so a reindex creates the same
// record that the first push did.
func ensurePackage(
	ctx context.Context,
	st format.Store,
	c repo.Config,
	name string,
) (model.Package, error) {
	p, err := st.Packages().Find(ctx, c.Key, name)
	if err == nil {
		return p, nil
	}
	if !errors.Is(err, kernel.ErrNotFound) {
		return model.Package{}, fmt.Errorf("docker: package %s: %w", name, err)
	}
	first, _, err := firstManifest(ctx, st.Items(), c, name)
	if err != nil {
		return model.Package{}, err
	}
	p, err = st.Packages().Ensure(ctx, model.Package{
		RepoKey: c.Key, Name: name, Type: c.PackageType, Created: first.Created,
	})
	if err != nil {
		return model.Package{}, fmt.Errorf("docker: package %s: %w", name, err)
	}
	return p, nil
}

// tagVersion returns the version for the tag folder of the image name;
// ok is false when the folder is no tag in the index.
func tagVersion(
	ctx context.Context,
	st format.Store,
	repoKey, name, folder string,
) (model.PackageVersion, bool, error) {
	p, err := st.Packages().Find(ctx, repoKey, name)
	if errors.Is(err, kernel.ErrNotFound) {
		return model.PackageVersion{}, false, nil
	}
	if err != nil {
		return model.PackageVersion{}, false, fmt.Errorf("docker: package %s: %w", name, err)
	}
	pv, err := st.Packages().Version(ctx, p.ID, folder)
	if errors.Is(err, kernel.ErrNotFound) {
		return model.PackageVersion{}, false, nil
	}
	if err != nil {
		return model.PackageVersion{}, false,
			fmt.Errorf("docker: version %s of %s: %w", folder, name, err)
	}
	return pv, true, nil
}

func link(ctx context.Context, st format.Store, pv model.PackageVersion, it model.Item) error {
	if err := st.Packages().LinkFile(ctx, model.VersionFile{
		VersionID: pv.ID, ItemID: it.ID,
	}); err != nil {
		return fmt.Errorf("docker: link %s: %w", it.FullPath(), err)
	}
	return nil
}

// syncTag makes the folder of the image name a version exactly while it
// holds a manifest: the version's time is the manifest's push, its files
// are every file in the folder, and its metadata names the chart a Helm
// manifest holds (tagMetadata).
func syncTag(
	ctx context.Context,
	env format.Env,
	c repo.Config,
	cached bool,
	name, folder string,
) error {
	st := env.Store
	dir := name + "/" + folder
	m, ok, err := FolderManifest(ctx, st.Items(), c.Key, cached, dir)
	if err != nil {
		return err
	}
	if !ok {
		return dropTag(ctx, st, c.Key, name, folder)
	}
	p, err := ensurePackage(ctx, st, c, name)
	if err != nil {
		return err
	}
	files, err := folderFiles(ctx, st, c.Key, cached, dir)
	if err != nil {
		return err
	}
	_, err = pkgindex.Sync(ctx, st, p, pkgindex.IndexedVersion{
		Version: folder, Created: PushTime(m), Metadata: tagMetadata(ctx, env.Blobs, m),
		Files: files,
	})
	return err //nolint:wrapcheck // pkgindex wraps its own
}

// folderFiles lists the IDs of the files directly in dir: the files of the
// tag folder's version.
func folderFiles(
	ctx context.Context,
	st format.Store,
	repoKey string,
	cached bool,
	dir string,
) ([]int64, error) {
	var ids []int64
	for page := (kernel.Page{Limit: pageSize}); ; {
		children, next, err := st.Items().Children(ctx, repoKey, cached, dir, page)
		if err != nil {
			return nil, fmt.Errorf("docker: list %s: %w", dir, err)
		}
		for _, f := range children {
			if !f.Folder {
				ids = append(ids, f.ID)
			}
		}
		if next == "" {
			return ids, nil
		}
		page.After = next
	}
}

// dropTag removes the version of a folder that no longer holds a manifest,
// with its remaining file links.
func dropTag(ctx context.Context, st format.Store, repoKey, name, folder string) error {
	pv, ok, err := tagVersion(ctx, st, repoKey, name, folder)
	if err != nil || !ok {
		return err
	}
	if err := st.Packages().DeleteVersion(ctx, pv.ID); err != nil {
		return fmt.Errorf("docker: delete version %s of %s: %w", folder, name, err)
	}
	return nil
}

// syncPackage keeps the image a package exactly while it holds a manifest.
func syncPackage(ctx context.Context, st format.Store, c repo.Config, name string) error {
	_, has, err := firstManifest(ctx, st.Items(), c, name)
	if err != nil {
		return err
	}
	if has {
		_, err := ensurePackage(ctx, st, c, name)
		return err
	}
	p, err := st.Packages().Find(ctx, c.Key, name)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	if err == nil {
		err = st.Packages().Delete(ctx, p.ID)
	}
	if err != nil {
		return fmt.Errorf("docker: drop package %s: %w", name, err)
	}
	return nil
}

// affected collects the tag folders and images a removal touched.
type affected struct {
	isCached bool
	// tags maps name/folder to the image and its folder.
	tags   map[string][2]string
	images map[string]bool
}

func (a *affected) add(it model.Item) {
	name, folder, ok := imageFolder(it)
	if !ok || folder == UploadsFolder {
		return
	}
	if a.images == nil {
		a.tags, a.images, a.isCached = map[string][2]string{}, map[string]bool{}, it.Cached
	}
	a.images[name] = true
	if !IsDigestFolder(folder) {
		a.tags[name+"/"+folder] = [2]string{name, folder}
	}
}

// ArchiveDeleted withdraws tag entries that lost their manifest. If a
// different manifest survives, its blob can describe a different Helm chart
// and the worker refreshes that tag from the surviving tree.
func (Handler) ArchiveDeleted(ctx context.Context, env format.Env, c repo.Config, removed []model.Item, wholeVersion bool) error {
	var a affected
	for _, it := range removed {
		if isManifest(it.Name) {
			a.add(it)
		}
	}
	reindex := false
	for _, k := range slices.Sorted(maps.Keys(a.tags)) {
		tag := a.tags[k]
		_, exists, err := FolderManifest(ctx, env.Store.Items(), c.Key, a.isCached, k)
		if err != nil {
			return err
		}
		if exists {
			reindex = true
			continue
		}
		if err := dropTag(ctx, env.Store, c.Key, tag[0], tag[1]); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(a.images)) {
		if err := syncPackage(ctx, env.Store, c, name); err != nil {
			return err
		}
	}
	if reindex && !wholeVersion {
		return env.ReindexArchive(ctx) //nolint:wrapcheck // the archive service names its own work
	}
	return nil
}

// sync settles every affected tag, then every affected image, in path
// order so the index changes the same way on every store.
func (a affected) sync(ctx context.Context, env format.Env, c repo.Config) error {
	for _, k := range slices.Sorted(maps.Keys(a.tags)) {
		t := a.tags[k]
		if err := syncTag(ctx, env, c, a.isCached, t[0], t[1]); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(a.images)) {
		if err := syncPackage(ctx, env.Store, c, name); err != nil {
			return err
		}
	}
	return nil
}

// reindex brings the package index of the image repository c back in line
// with its item tree, which stays the source of truth (decision 0018) and
// for a remote repository is its cache (pkgindex.Stored): every image
// holding a manifest is a package, dated by its earliest manifest when
// indexed afresh, and every tag folder holding one a version with exactly
// its folder's files; pkgindex.Reconcile drops the rest and keeps what the
// tree still backs, so after the hooks' own maintenance nothing changes.
func reindex(ctx context.Context, env format.Env, c repo.Config) error {
	st := env.Store
	err := st.Tx(ctx, func(ctx context.Context) error {
		hits, err := st.Items().Search(ctx, &aql.Query{Criteria: aql.And{
			aql.RepoSet{Refs: []aql.RepoRef{pkgindex.Stored(c)}},
			&aql.FieldCriterion{Field: aql.FieldType, Op: aql.OpEq, Text: "file"},
			aql.Or{
				&aql.FieldCriterion{Field: aql.FieldName, Op: aql.OpEq, Text: ManifestFile},
				&aql.FieldCriterion{Field: aql.FieldName, Op: aql.OpEq, Text: ListManifestFile},
			},
		}}, aql.Options{})
		if err != nil {
			return fmt.Errorf("docker: manifests of %s: %w", c.Key, err)
		}
		var a affected
		for _, h := range hits {
			a.add(h.Item)
		}
		want, err := a.indexed(ctx, env, c)
		if err != nil {
			return err
		}
		return pkgindex.Reconcile(ctx, st, c, want) //nolint:wrapcheck // pkgindex wraps its own
	})
	if err != nil {
		return err //nolint:wrapcheck // the transaction returns ours
	}
	return nil
}

// indexed reads the index a's images and tags make: each image dated by its
// earliest manifest, each tag folder a version dated by its manifest's push
// and described as syncTag describes it.
func (a affected) indexed(
	ctx context.Context,
	env format.Env,
	c repo.Config,
) ([]pkgindex.Indexed, error) {
	st := env.Store
	byImage := map[string]*pkgindex.Indexed{}
	for _, name := range slices.Sorted(maps.Keys(a.images)) {
		first, _, err := firstManifest(ctx, st.Items(), c, name)
		if err != nil {
			return nil, err
		}
		byImage[name] = &pkgindex.Indexed{Name: name, Created: first.Created}
	}
	for _, k := range slices.Sorted(maps.Keys(a.tags)) {
		name, folder := a.tags[k][0], a.tags[k][1]
		dir := name + "/" + folder
		m, ok, err := FolderManifest(ctx, st.Items(), c.Key, a.isCached, dir)
		if err != nil {
			return nil, err
		}
		if !ok {
			// The search found a manifest here; one gone since is no tag.
			continue
		}
		files, err := folderFiles(ctx, st, c.Key, a.isCached, dir)
		if err != nil {
			return nil, err
		}
		p := byImage[name]
		p.Versions = append(p.Versions, pkgindex.IndexedVersion{
			Version: folder, Created: PushTime(m), Metadata: tagMetadata(ctx, env.Blobs, m),
			Files: files,
		})
	}
	out := make([]pkgindex.Indexed, 0, len(byImage))
	for _, name := range slices.Sorted(maps.Keys(byImage)) {
		out = append(out, *byImage[name])
	}
	return out, nil
}
