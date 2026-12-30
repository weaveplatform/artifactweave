package storetest

import (
	"context"
	"fmt"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// runArchivedItems covers archived items (decision 0024).
func runArchivedItems(t *testing.T, newStore Factory) {
	t.Run("ArchivedItems", func(t *testing.T) { testArchivedItems(t, newStore(t)) })
	t.Run("ArchivedProjectScope", func(t *testing.T) { testArchivedProjectScope(t, newStore(t)) })
	t.Run("ArchiveRestoreLookup", func(t *testing.T) { archiveRestoreLookup(t, newStore(t)) })
	t.Run("ArchivedManifests", func(t *testing.T) { archivedManifests(t, newStore(t)) })
	t.Run("ArchivedBelow", func(t *testing.T) { archivedBelow(t, newStore(t)) })
}

// archivedManifests covers the Smart Archiving manifest name: kept on its one
// record, unique per namespace, found by name and listed alone on request.
func archivedManifests(t *testing.T, s port.Store) {
	t.Helper()
	ctx := t.Context()
	a := s.ArchivedItems()
	reader := a.(port.ArchivedRestoreReader)
	lead := fxArchived("libs", "com/acme/app/1.1/app-1.1.jar", 1)
	lead.ManifestName = "app-1.1-11.json"
	lead = storekit.Get[model.ArchivedItem](t)(a.AddItem(ctx, lead))
	member := fxArchived("libs", "com/acme/app/1.1/app-1.1.pom", 1)
	member = storekit.Get[model.ArchivedItem](t)(a.AddItem(ctx, member))
	storekit.Same(t, "unnamed member", "", member.ManifestName)
	storekit.Same(t, "found by name", lead, storekit.Get[model.ArchivedItem](t)(reader.Manifest(ctx, lead.Namespace, lead.ManifestName)))
	for _, miss := range [][2]string{{"another", lead.ManifestName}, {lead.Namespace, "app-1.1-12.json"}, {lead.Namespace, ""}} {
		_, err := reader.Manifest(ctx, miss[0], miss[1])
		storekit.WantErr(t, err, kernel.ErrNotFound)
	}
	clash := fxArchived("other", "x/app-1.1.jar", 2)
	clash.ManifestName = lead.ManifestName
	_, err := a.AddItem(ctx, clash)
	storekit.WantErr(t, err, kernel.ErrConflict)
	clash.Namespace = "another"
	_ = storekit.Get[model.ArchivedItem](t)(a.AddItem(ctx, clash))
	listed := storekit.Pages(t, 10, func(p kernel.Page) ([]model.ArchivedItem, string, error) {
		return a.Items(ctx, port.ArchivedFilter{RepoKey: "libs", ManifestsOnly: true}, p)
	})
	storekit.Same(t, "manifest records only", []model.ArchivedItem{lead}, listed)
}

func testArchivedProjectScope(t *testing.T, s port.Store) {
	ctx := t.Context()
	as := s.ArchivedItems()
	global := &model.ArchivedProject{}
	old := &model.ArchivedProject{Key: "alpha", Incarnation: "old"}
	current := &model.ArchivedProject{Key: "alpha", Incarnation: "current"}
	foreign := &model.ArchivedProject{Key: "beta", Incarnation: "foreign"}
	projects := []*model.ArchivedProject{old, nil, current, foreign, global, current}
	rows := make([]model.ArchivedItem, 0, len(projects))
	for i, project := range projects {
		row := fxArchived("same-repo", "same-file", i+1)
		row.Project = project
		saved := storekit.Get[model.ArchivedItem](t)(as.AddItem(ctx, row))
		loaded := storekit.Get[model.ArchivedItem](t)(as.Item(ctx, saved.ID))
		storekit.Same(t, "archived project round trip", project, loaded.Project)
		rows = append(rows, loaded)
	}
	for _, tc := range []struct {
		name  string
		scope *model.ArchivedProject
		want  []model.ArchivedItem
	}{
		{"global and unclassified", global, []model.ArchivedItem{rows[1], rows[4]}},
		{"current lifetime", current, []model.ArchivedItem{rows[2], rows[5]}},
		{"old lifetime", old, []model.ArchivedItem{rows[0]}},
		{"foreign lifetime", foreign, []model.ArchivedItem{rows[3]}},
		{"unrestricted inventory", nil, rows},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filter := port.ArchivedFilter{RepoKey: "same-repo", Project: tc.scope}
			got := storekit.Pages(t, 1, func(page kernel.Page) ([]model.ArchivedItem, string, error) {
				return as.Items(ctx, filter, page)
			})
			storekit.Same(t, "scope before pagination", tc.want, got)
		})
	}
	bad := fxArchived("same-repo", "invalid-provenance", 7)
	bad.Project = &model.ArchivedProject{Key: "alpha"}
	_, err := as.AddItem(ctx, bad)
	storekit.WantErr(t, err, kernel.ErrInvalid)
}

// fxArchived builds the archived copy of repoKey/full.
func fxArchived(repoKey, full string, i int) model.ArchivedItem {
	parent, name, depth, err := kernel.SplitItemPath(full)
	if err != nil {
		panic(err)
	}
	return model.ArchivedItem{
		Namespace: "ns-1",
		Item: model.Item{
			ID:      int64(100 + i),
			RepoKey: repoKey,
			Path:    parent,
			Name:    name,
			Depth:   depth,
			Size: int64(
				10 * i,
			),
			Actual:     testBlob(i).Checksums,
			Original:   kernel.Checksums{SHA1: testBlob(i).Checksums.SHA1},
			MimeType:   "application/java-archive",
			Created:    storekit.At(i),
			CreatedBy:  "ci",
			Modified:   storekit.At(i + 1),
			ModifiedBy: "ci",
			Updated:    storekit.At(i + 2),
		},
		Properties: model.Properties{"build.number": {fmt.Sprint(i)}, "env": {"dev", "prod"}},
		Stats: model.ItemStats{
			DownloadCount:    int64(i),
			LastDownloaded:   storekit.At(i + 3),
			LastDownloadedBy: "u",
		},
		PackageType:    "maven",
		PackageName:    "com.acme:app",
		PackageVersion: fmt.Sprintf("1.%d", i),
		PolicyKey:      []string{"p-a", "p-b"}[i%2],
		ExecutionID:    int64(i%2 + 1),
		ArchivedAt:     storekit.At(i + 10),
		ColdBlobSHA256: testBlob(i).Checksums.SHA256,
	}
}

func testArchivedItems(t *testing.T, s port.Store) {
	ctx := context.Background()
	as := s.ArchivedItems()
	var added []model.ArchivedItem
	add := func(a model.ArchivedItem) model.ArchivedItem {
		t.Helper()
		got := storekit.Get[model.ArchivedItem](t)(as.AddItem(ctx, a))
		if got.ID <= 0 {
			t.Fatalf("archived item ID = %d", got.ID)
		}
		a.ID = got.ID
		storekit.Same(t, "AddItem", a, got)
		added = append(added, a)
		return a
	}
	first := add(fxArchived("libs", "com/acme/app.jar", 1))
	key := port.ArchivedVersionKey{
		Namespace: first.Namespace, RepoKey: first.Item.RepoKey, PackageType: first.PackageType,
		PackageName: first.PackageName, PackageVersion: first.PackageVersion,
	}
	storekit.Same(t, "HasVersion", true, storekit.Get[bool](t)(as.HasVersion(ctx, key)))
	foreign := key
	foreign.Namespace = "different-namespace"
	storekit.Same(t, "HasVersion in another namespace", false, storekit.Get[bool](t)(as.HasVersion(ctx, foreign)))
	storekit.Same(t, "Item", first, storekit.Get[model.ArchivedItem](t)(as.Item(ctx, first.ID)))
	_, err := as.Item(ctx, first.ID+100)
	storekit.WantErr(t, err, kernel.ErrNotFound)

	// A second archived copy of the same path lists first.
	second := fxArchived("libs", "com/acme/app.jar", 2)
	second.ExpiresAt = storekit.At(30)
	second = add(second)
	add(fxArchived("libs", "com/acme/other.jar", 3))
	root := fxArchived("other", "readme.txt", 4)
	root.ExpiresAt = storekit.At(25)
	root = add(root)
	late := fxArchived("libs", "z.jar", 5)
	late.ExpiresAt = storekit.At(40)
	late = add(late)

	storekit.Same(t, "FindItems", []model.ArchivedItem{second, first},
		storekit.Get[[]model.ArchivedItem](t)(as.FindItems(ctx, "libs", "/com/acme/app.jar")))
	storekit.Same(t, "FindItems at the root", []model.ArchivedItem{root},
		storekit.Get[[]model.ArchivedItem](t)(as.FindItems(ctx, "other", "readme.txt")))
	storekit.Same(t, "FindItems none", []model.ArchivedItem(nil),
		storekit.Get[[]model.ArchivedItem](t)(as.FindItems(ctx, "other", "com/acme/app.jar")))
	_, err = as.FindItems(ctx, "libs", "a/../b")
	storekit.WantErr(t, err, kernel.ErrInvalid)
	bad := fxArchived("libs", "x.jar", 6)
	bad.Item.Path, bad.Item.Name = ".", ""
	_, err = as.AddItem(ctx, bad)
	storekit.WantErr(t, err, kernel.ErrInvalid)

	ids := func(f port.ArchivedFilter) []int64 {
		page := storekit.Pages(t, 2, func(p kernel.Page) ([]model.ArchivedItem, string, error) {
			return as.Items(ctx, f, p)
		})
		out := make([]int64, 0, len(page))
		for _, v := range page {
			out = append(out, v.ID)
		}
		return out
	}
	id := func(i int) int64 { return added[i-1].ID }
	storekit.Same(
		t,
		"Items",
		[]int64{id(1), id(2), id(3), id(4), id(5)},
		ids(port.ArchivedFilter{}),
	)
	storekit.Same(
		t,
		"Items(libs)",
		[]int64{id(1), id(2), id(3), id(5)},
		ids(port.ArchivedFilter{RepoKey: "libs"}),
	)
	storekit.Same(
		t,
		"Items(policy p-b)",
		[]int64{id(1), id(3), id(5)},
		ids(port.ArchivedFilter{PolicyKey: "p-b"}),
	)
	storekit.Same(
		t,
		"Items(execution 1)",
		[]int64{id(2), id(4)},
		ids(port.ArchivedFilter{ExecutionID: 1}),
	)
	_, _, err = as.Items(
		ctx,
		port.ArchivedFilter{},
		kernel.Page{After: kernel.Cursor("not-a-number")},
	)
	storekit.WantErr(t, err, kernel.ErrInvalidCursor)
	_, _, err = as.Items(ctx, port.ArchivedFilter{}, kernel.Page{After: "%%%"})
	storekit.WantErr(t, err, kernel.ErrInvalidCursor)

	storekit.Same(t, "ExpiredItems", []model.ArchivedItem{root, second},
		storekit.Get[[]model.ArchivedItem](t)(as.ExpiredItems(ctx, storekit.At(35), 0)))
	storekit.Same(t, "ExpiredItems limited", []model.ArchivedItem{root},
		storekit.Get[[]model.ArchivedItem](t)(as.ExpiredItems(ctx, storekit.At(35), 1)))
	storekit.Same(t, "ExpiredItems at the boundary", []model.ArchivedItem{root},
		storekit.Get[[]model.ArchivedItem](t)(as.ExpiredItems(ctx, storekit.At(30), 0)))

	// Returned values are copies.
	got := storekit.Get[model.ArchivedItem](t)(as.Item(ctx, first.ID))
	got.Properties["env"][0] = "changed"
	storekit.Same(
		t,
		"Item after mutating a copy",
		first,
		storekit.Get[model.ArchivedItem](t)(as.Item(ctx, first.ID)),
	)

	storekit.Must(t, as.DeleteItem(ctx, first.ID))
	_, err = as.Item(ctx, first.ID)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.WantErr(t, as.DeleteItem(ctx, first.ID), kernel.ErrNotFound)
}

func archiveRestoreLookup(t *testing.T, s port.Store) {
	t.Helper()
	ctx := t.Context()
	a := s.ArchivedItems()
	reader := a.(port.ArchivedRestoreReader)
	item := fxArchived("libs", "pkg/file.bin", 1)
	first := storekit.Get[model.ArchivedItem](t)(a.AddItem(ctx, item))
	second := item
	second.Item.Name = "metadata.json"
	second = storekit.Get[model.ArchivedItem](t)(a.AddItem(ctx, second))
	otherNamespace := item
	otherNamespace.Namespace = "another"
	_ = storekit.Get[model.ArchivedItem](t)(a.AddItem(ctx, otherNamespace))
	otherExecution := item
	otherExecution.ExecutionID++
	newest := storekit.Get[model.ArchivedItem](t)(a.AddItem(ctx, otherExecution))
	storekit.Same(t, "newest exact file in its namespace", newest,
		storekit.Get[model.ArchivedItem](t)(reader.RestoreItem(ctx, item.Namespace, item.Item.RepoKey, item.Item.FullPath())))
	_, err := reader.RestoreItem(ctx, "unknown", item.Item.RepoKey, item.Item.FullPath())
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, err = reader.RestoreItem(ctx, item.Namespace, item.Item.RepoKey, "../file.bin")
	storekit.WantErr(t, err, kernel.ErrInvalid)
	key := port.ArchivedVersionKey{
		Namespace: first.Namespace, RepoKey: first.Item.RepoKey, PackageType: first.PackageType,
		PackageName: first.PackageName, PackageVersion: first.PackageVersion,
	}
	storekit.Same(t, "exact version lifetime in ID order", []model.ArchivedItem{first, second},
		storekit.Get[[]model.ArchivedItem](t)(reader.RestoreVersion(ctx, key, first.ExecutionID, 3)))
	storekit.Same(t, "maximum rows enforced by lookup", []model.ArchivedItem{first},
		storekit.Get[[]model.ArchivedItem](t)(reader.RestoreVersion(ctx, key, first.ExecutionID, 1)))
	for _, limit := range []int{0, -1} {
		storekit.Same(t, "non-positive limit returns no files", []model.ArchivedItem{},
			storekit.Get[[]model.ArchivedItem](t)(reader.RestoreVersion(ctx, key, first.ExecutionID, limit)))
	}
}

// archivedBelow holds ArchivedFilter.Below: the records of the files below
// a folder at any depth, by whole segments, with a path's wildcard
// characters literal, and combined with the other filters.
func archivedBelow(t *testing.T, s port.Store) {
	t.Helper()
	ctx := t.Context()
	a := s.ArchivedItems()
	add := func(repoKey, full string, i int, execution int64) model.ArchivedItem {
		t.Helper()
		record := fxArchived(repoKey, full, i)
		record.ExecutionID = execution
		return storekit.Get[model.ArchivedItem](t)(a.AddItem(ctx, record))
	}
	direct := add("libs", ".evidence/a_/d1/doc.json", 1, 7)
	deep := add("libs", ".evidence/a_/d1/attachments/scan.pdf", 2, 7)
	other := add("libs", ".evidence/a_/d2/doc.json", 3, 8)
	// A sibling whose name only starts with the folder's, one "_" would
	// match as a wildcard, a file at the folder's own level, another
	// repository and the root.
	add("libs", ".evidence/a_x/d1/doc.json", 4, 7)
	add("libs", ".evidence/ab/d1/doc.json", 5, 7)
	add("libs", ".evidence/a_", 6, 7)
	add("other", ".evidence/a_/d1/doc.json", 7, 7)
	add("libs", "top.bin", 8, 7)
	list := func(f port.ArchivedFilter) []model.ArchivedItem {
		t.Helper()
		return storekit.Pages(t, 1, func(p kernel.Page) ([]model.ArchivedItem, string, error) {
			return a.Items(ctx, f, p)
		})
	}
	storekit.Same(t, "below a folder", []model.ArchivedItem{direct, deep, other},
		list(port.ArchivedFilter{RepoKey: "libs", Below: ".evidence/a_"}))
	storekit.Same(t, "below a folder, one execution", []model.ArchivedItem{direct, deep},
		list(port.ArchivedFilter{RepoKey: "libs", ExecutionID: 7, Below: ".evidence/a_"}))
	storekit.Same(t, "below a deeper folder", []model.ArchivedItem{deep},
		list(port.ArchivedFilter{RepoKey: "libs", Below: ".evidence/a_/d1/attachments"}))
	storekit.Same(t, "below a folder with nothing", []model.ArchivedItem(nil),
		list(port.ArchivedFilter{RepoKey: "libs", Below: ".evidence/a"}))
}
