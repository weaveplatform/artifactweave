package sql_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

func TestAccArchivePublicationSQL(t *testing.T) {
	sqltest.RunModule(t, appsql.Modules(), func(db *dialect.Store) *appsql.Store {
		return appsql.New(db.DB(), db.Dialect(), nil)
	}, func(t *testing.T, newStore func(*testing.T) *appsql.Store) {
		s := newStore(t)
		ctx := t.Context()
		hot := storekit.Get[*fs.Store](t)(fs.New(t.TempDir()))
		cold := storekit.Get[*fs.Store](t)(fs.New(t.TempDir()))
		at := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
		items := &item.Service{Store: s, Blobs: hot, Now: func() time.Time { return at }}
		cfg := *repo.Defaults(&repo.Config{Key: "origin-archive-libs", Class: repo.Local, ProjectKey: "origin"})
		storekit.Must(t, s.Repos().Create(ctx, cfg))
		items.ProjectIncarnation = func(ctx context.Context, project string) (string, error) {
			storekit.Same(t, "resolve original repository owner", cfg.ProjectKey, project)
			storekit.Same(t, "resolve ownership in publication transaction", true, s.InTx(ctx))
			return "original-lifetime", nil
		}
		versions := s.Packages()
		p := storekit.Get[model.Package](t)(versions.Ensure(ctx, model.Package{RepoKey: cfg.Key, Name: "p", Type: cfg.PackageType, Created: at}))
		pv := storekit.Get[model.PackageVersion](t)(versions.PutVersion(ctx, model.PackageVersion{PackageID: p.ID, Version: "1", Created: at}))
		var files []model.Item
		for _, name := range []string{"sample/1/main.bin", "sample/1/manifest.json"} {
			it := storekit.Get[model.Item](t)(items.Deploy(ctx, item.Deploy{
				Target: item.Target{Repo: cfg, Path: name}, Body: strings.NewReader(name),
			}))
			storekit.Must(t, versions.LinkFile(ctx, model.VersionFile{VersionID: pv.ID, ItemID: it.ID}))
			files = append(files, it)
		}
		ref := artapi.IndexVersion{ID: pv.ID, Version: pv.Version, Package: artapi.IndexPackage{
			ID: p.ID, Name: p.Name, Repository: artapi.IndexRepository{
				Key: cfg.Key, Class: cfg.Class, PackageType: cfg.PackageType, Project: cfg.ProjectKey,
			},
		}}
		version := storekit.Get[artapi.IndexVersion](t)(versions.(port.PackageIndexPages).IndexVersion(ctx, ref, 0))
		req := artapi.ArchiveRequest{Repository: cfg.Key, Version: &version, Namespace: "ns", PolicyKey: "policy", ExecutionID: 1}
		move := item.NewArchiveMover(s, items, cold, nil)
		leaseLost := errors.New("lease lost")
		checks := artapi.ArchiveChecks{
			Authorize: func(context.Context) error { return nil },
			Record:    func(context.Context, artapi.ArchiveResult) error { return leaseLost },
		}
		failedLookup := errors.New("project lookup failed")
		lookup := items.ProjectIncarnation
		items.ProjectIncarnation = func(context.Context, string) (string, error) { return "", failedLookup }
		_, err := move.Move(ctx, req, false, checks)
		storekit.WantErr(t, err, failedLookup)
		items.ProjectIncarnation = lookup
		_, err = move.Move(ctx, req, false, checks)
		storekit.WantErr(t, err, leaseLost)
		_ = storekit.Get[model.PackageVersion](t)(versions.Version(ctx, p.ID, pv.Version))
		for _, it := range files {
			_ = storekit.Get[model.Item](t)(s.Items().Get(ctx, cfg.Key, false, it.FullPath()))
			_, err := s.ColdBlobs().Get(ctx, it.Actual.SHA256)
			storekit.WantErr(t, err, kernel.ErrNotFound)
			trash := storekit.Get[[]model.TrashEntry](t)(s.Trash().Find(ctx, cfg.Key, it.FullPath()))
			storekit.Same(t, "rollback leaves trash empty", 0, len(trash))
		}
		checks.Record = func(context.Context, artapi.ArchiveResult) error { return nil }
		out := storekit.Get[artapi.ArchiveResult](t)(move.Move(ctx, req, false, checks))
		storekit.Same(t, "complete move", int64(2), out.Files)
		_, err = versions.Version(ctx, p.ID, pv.Version)
		storekit.WantErr(t, err, kernel.ErrNotFound)
		for _, it := range files {
			_, err := s.Items().Get(ctx, cfg.Key, false, it.FullPath())
			storekit.WantErr(t, err, kernel.ErrNotFound)
			ref := storekit.Get[blob.Blob](t)(s.ColdBlobs().Get(ctx, it.Actual.SHA256))
			storekit.Same(t, "cold reference published", int64(1), ref.Refs)
		}
		archived := s.ArchivedItems()
		first := storekit.Get[[]model.ArchivedItem](t)(archived.FindItems(ctx, cfg.Key, files[0].FullPath()))
		storekit.Same(t, "one archived copy", 1, len(first))
		wantProject := &model.ArchivedProject{Key: cfg.ProjectKey, Incarnation: "original-lifetime"}
		storekit.Same(t, "original repository lifetime", wantProject, first[0].Project)
		cfg.ProjectKey = "new-owner"
		storekit.Must(t, s.Repos().Update(ctx, cfg))
		page := func(project *model.ArchivedProject) []model.ArchivedItem {
			return storekit.Pages(t, 1, func(p kernel.Page) ([]model.ArchivedItem, string, error) {
				return archived.Items(ctx, port.ArchivedFilter{RepoKey: cfg.Key, Project: project}, p)
			})
		}
		storekit.Same(t, "original project has both files after reassignment", 2, len(page(wantProject)))
		storekit.Same(t, "replacement owner cannot see previous archives", 0, len(page(
			&model.ArchivedProject{Key: cfg.ProjectKey, Incarnation: "new-lifetime"},
		)))
		storekit.Same(t, "recreated project cannot see previous archives", 0, len(page(
			&model.ArchivedProject{Key: wantProject.Key, Incarnation: "new-lifetime"},
		)))
	}, sqltest.WithPostgres())
}
