package item

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

func archiveRestoreTestPath(row model.ArchivedItem) artapi.ArchiveRestorePath {
	return artapi.ArchiveRestorePath{Namespace: row.Namespace, Repository: row.Item.RepoKey, Path: row.Item.FullPath()}
}

func planRestoreInTx(
	ctx context.Context, w *world, restorer artapi.ArchiveRestore, request artapi.ArchiveRestorePlan,
) ([]artapi.ArchiveRestoreUnit, error) {
	var units []artapi.ArchiveRestoreUnit
	err := w.db.Tx(ctx, func(ctx context.Context) error {
		var err error
		units, err = restorer.PlanArchiveRestore(ctx, request)
		return err
	})
	return units, err
}

func TestAccArchiveRestorePlanChecksSelectionAndExpansion(t *testing.T) {
	w, archived, _, records := archivedRestoreUnit(t)
	ctx := t.Context()
	admin := storekit.Get[context.Context](t)(restoreAdmin(ctx))
	restore := NewArchiveRestorer(w.db, w.svc, archived, nil)
	principal := artapi.ArchiveRestorePlan{
		Original: true,
		Selection: artapi.ArchiveRestoreSelection{
			Paths:        []artapi.ArchiveRestorePath{archiveRestoreTestPath(records[0]), archiveRestoreTestPath(records[1])},
			WholeVersion: true, MaxFiles: 2,
		},
	}

	t.Run("selection needs a cold tier and active transaction", func(t *testing.T) {
		noTier := NewArchiveRestorer(w.db, w.svc, nil, nil)
		_, err := planRestoreInTx(admin, w, noTier, principal)
		storekit.WantErr(t, err, artapi.ErrColdTierUnavailable)
		_, err = restore.PlanArchiveRestore(admin, principal)
		storekit.WantErr(t, err, kernel.ErrInvalid)
		invalid := principal
		invalid.Selection.MaxFiles = 0
		_, err = planRestoreInTx(admin, w, restore, invalid)
		storekit.WantErr(t, err, kernel.ErrInvalid)
	})

	t.Run("two paths in one archived version form one unit", func(t *testing.T) {
		units := storekit.Get[[]artapi.ArchiveRestoreUnit](t)(planRestoreInTx(admin, w, restore, principal))
		storekit.Same(t, "one package restore unit", 1, len(units))
		storekit.Same(t, "whole version selected", true, units[0].WholeVersion)
		storekit.Same(t, "both archived files selected in order", []artapi.ArchiveRestoreFile{
			{ID: records[0].ID, Size: records[0].Item.Size, SHA: records[0].ColdBlobSHA256, Path: "libs/example/1.0/file.bin"},
			{ID: records[1].ID, Size: records[1].Item.Size, SHA: records[1].ColdBlobSHA256, Path: "libs/example/1.0/manifest.json"},
		}, units[0].Files)
		tooSmall := principal
		tooSmall.Selection.MaxFiles = 1
		units, err := planRestoreInTx(admin, w, restore, tooSmall)
		storekit.WantErr(t, err, kernel.ErrInvalid)
		storekit.Same(t, "no partial plan on expansion overflow", 0, len(units))
	})

	t.Run("namespaced selection rejects missing folders and unindexed packages", func(t *testing.T) {
		missing := archiveRestoreTestPath(records[0])
		missing.Namespace = "other-namespace"
		folder := records[0]
		folder.Item.Name, folder.Item.Folder = "folder", true
		folder = storekit.Get[model.ArchivedItem](t)(w.db.ArchivedItems().AddItem(ctx, folder))
		unindexed := records[0]
		unindexed.Item.Name, unindexed.PackageVersion = "not-a-version", ""
		unindexed = storekit.Get[model.ArchivedItem](t)(w.db.ArchivedItems().AddItem(ctx, unindexed))
		for _, tc := range []struct {
			source artapi.ArchiveRestorePath
			want   error
		}{
			{missing, kernel.ErrNotFound},
			{archiveRestoreTestPath(folder), kernel.ErrInvalid},
			{archiveRestoreTestPath(unindexed), kernel.ErrInvalid},
		} {
			request := principal
			request.Selection.Paths = []artapi.ArchiveRestorePath{tc.source}
			units, err := planRestoreInTx(admin, w, restore, request)
			storekit.WantErr(t, err, tc.want)
			storekit.Same(t, "no plan for inadmissible source", 0, len(units))
		}
	})
}

func TestAccArchiveRestorePlanRefusesCollidingDestinations(t *testing.T) {
	ctx := t.Context()
	w, archived, _, records := archivedRestoreUnit(t)
	admin := storekit.Get[context.Context](t)(restoreAdmin(ctx))
	restore := NewArchiveRestorer(w.db, w.svc, archived, nil)
	add := func(parent, name string) artapi.ArchiveRestorePath {
		t.Helper()
		other := records[0]
		other.Item.RepoKey, other.Item.Path, other.Item.Name = "other-source", parent, name
		return archiveRestoreTestPath(storekit.Get[model.ArchivedItem](t)(w.db.ArchivedItems().AddItem(ctx, other)))
	}
	first := archiveRestoreTestPath(records[0])
	samePath := add(records[0].Item.Path, records[0].Item.Name)
	parentFile := add(kernel.RootPath, "example")
	sameVersion := add("different/path", "different.bin")
	for _, tc := range []struct {
		name  string
		paths []artapi.ArchiveRestorePath
		whole bool
	}{
		{"two sources write the same file", []artapi.ArchiveRestorePath{first, samePath}, false},
		{"planned parent conflicts with a later file", []artapi.ArchiveRestorePath{first, parentFile}, false},
		{"planned file conflicts with a later parent", []artapi.ArchiveRestorePath{parentFile, first}, false},
		{"two sources write the same package version", []artapi.ArchiveRestorePath{first, sameVersion}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := artapi.ArchiveRestorePlan{
				Target:    artapi.ArchiveRestoreLocation{Repository: w.loc.Key, Rule: "central"},
				Selection: artapi.ArchiveRestoreSelection{Paths: tc.paths, WholeVersion: tc.whole, MaxFiles: 3},
			}
			units, err := planRestoreInTx(admin, w, restore, request)
			storekit.WantErr(t, err, kernel.ErrInvalid)
			storekit.Same(t, "no partial plan on collision", 0, len(units))
		})
	}
	assertArchiveRestoreUnpublished(t, w, records)
}

func TestAccArchiveRestoreRefusesStaleOrIneligibleTargetsBeforeStaging(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*testing.T, *world, *artapi.ArchiveRestoreUnit, *artapi.ArchiveRestoreChecks, []model.ArchivedItem)
		want error
	}{
		{"archived record removed before execution", func(t *testing.T, w *world, _ *artapi.ArchiveRestoreUnit, _ *artapi.ArchiveRestoreChecks, rows []model.ArchivedItem) {
			storekit.Must(t, w.db.ArchivedItems().DeleteItem(t.Context(), rows[1].ID))
		}, kernel.ErrNotFound},
		{"selected checksum disagrees with record", func(_ *testing.T, _ *world, u *artapi.ArchiveRestoreUnit, _ *artapi.ArchiveRestoreChecks, _ []model.ArchivedItem) {
			u.Files[1].SHA = u.Files[0].SHA
		}, kernel.ErrConflict},
		{"file belongs to another archive run", func(t *testing.T, w *world, u *artapi.ArchiveRestoreUnit, _ *artapi.ArchiveRestoreChecks, rows []model.ArchivedItem) {
			other := rows[1]
			other.ExecutionID++
			other = storekit.Get[model.ArchivedItem](t)(w.db.ArchivedItems().AddItem(t.Context(), other))
			u.Files[1].ID = other.ID
		}, kernel.ErrConflict},
		{"missing repository", func(_ *testing.T, _ *world, u *artapi.ArchiveRestoreUnit, _ *artapi.ArchiveRestoreChecks, _ []model.ArchivedItem) {
			u.Destinations[0].Repository = "absent"
		}, kernel.ErrNotFound},
		{"repository key reused", func(_ *testing.T, _ *world, u *artapi.ArchiveRestoreUnit, _ *artapi.ArchiveRestoreChecks, _ []model.ArchivedItem) {
			u.Destinations[0].Incarnation = "old-repository"
		}, kernel.ErrConflict},
		{"caller was not rebound after authentication", func(_ *testing.T, _ *world, _ *artapi.ArchiveRestoreUnit, checks *artapi.ArchiveRestoreChecks, _ []model.ArchivedItem) {
			checks.Authorize = func(ctx context.Context) (context.Context, error) { return ctx, nil }
		}, kernel.ErrUnauthenticated},
		{"destination check has no current decider", func(_ *testing.T, _ *world, _ *artapi.ArchiveRestoreUnit, checks *artapi.ArchiveRestoreChecks, _ []model.ArchivedItem) {
			checks.Authorize = func(ctx context.Context) (context.Context, error) {
				return kernel.WithPrincipal(ctx, kernel.Principal{Name: "archive-admin", Admin: true, Password: true}), nil
			}
		}, kernel.ErrForbidden},
		{"hot digest deletion is already in progress", func(t *testing.T, w *world, _ *artapi.ArchiveRestoreUnit, _ *artapi.ArchiveRestoreChecks, rows []model.ArchivedItem) {
			first := rows[0].Item
			_ = storekit.Get[blob.Blob](t)(w.db.Blobs().MarkDeleting(t.Context(), blob.Blob{Checksums: first.Actual, Size: first.Size}, at))
		}, port.ErrDeleting},
		{"destination denies write to second file", func(_ *testing.T, _ *world, _ *artapi.ArchiveRestoreUnit, checks *artapi.ArchiveRestoreChecks, rows []model.ArchivedItem) {
			checks.Authorize = func(ctx context.Context) (context.Context, error) {
				p := kernel.Principal{Name: "restore-user", Password: true}
				d := &accessapitest.Decider{AllowsFunc: func(_ accessapi.ResourceType, _ accessapi.Repo, p string, _ accessapi.Actions) bool {
					return p == rows[0].Item.FullPath()
				}}
				return accessapi.WithCaller(ctx, p, d), nil
			}
		}, kernel.ErrForbidden},
		{"destination parent is occupied by a file", func(t *testing.T, w *world, _ *artapi.ArchiveRestoreUnit, _ *artapi.ArchiveRestoreChecks, _ []model.ArchivedItem) {
			_ = storekit.Get[model.Item](t)(w.deploy("example", "existing parent file", kernel.Checksums{}))
		}, ErrExists},
		{"package type differs", func(t *testing.T, w *world, u *artapi.ArchiveRestoreUnit, _ *artapi.ArchiveRestoreChecks, _ []model.ArchivedItem) {
			rebindRestoreTestTarget(t, w, u, repo.Local, repo.Maven)
		}, kernel.ErrInvalid},
		{"remote repository is read only", func(t *testing.T, w *world, u *artapi.ArchiveRestoreUnit, _ *artapi.ArchiveRestoreChecks, _ []model.ArchivedItem) {
			rebindRestoreTestTarget(t, w, u, repo.Remote, w.loc.PackageType)
		}, kernel.ErrInvalid},
		{"package version already exists at destination", func(t *testing.T, w *world, _ *artapi.ArchiveRestoreUnit, _ *artapi.ArchiveRestoreChecks, rows []model.ArchivedItem) {
			ctx := t.Context()
			p := storekit.Get[model.Package](t)(w.db.Packages().Ensure(ctx, model.Package{
				RepoKey: w.loc.Key, Name: rows[0].PackageName, Type: w.loc.PackageType,
			}))
			_ = storekit.Get[model.PackageVersion](t)(w.db.Packages().PutVersion(ctx, model.PackageVersion{PackageID: p.ID, Version: rows[0].PackageVersion}))
		}, ErrExists},
		{"edge refuses direct writes", func(_ *testing.T, w *world, _ *artapi.ArchiveRestoreUnit, _ *artapi.ArchiveRestoreChecks, _ []model.ArchivedItem) {
			w.svc.EdgeRole = true
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			w, archived, unit, records := archivedRestoreUnit(t)
			calls := 0
			checks := archiveRestoreProgress(w, &calls)
			tc.edit(t, w, &unit, &checks, records)
			err := NewArchiveRestorer(w.db, w.svc, archived, nil).RestoreArchiveUnit(ctx, unit, checks)
			if tc.want == nil {
				var rejected *format.RejectionError
				if !errors.As(err, &rejected) {
					t.Fatalf("want edge rejection, got %v", err)
				}
				// The routes answer the first API error of the chain, which must
				// say why and not only "Forbidden".
				var answer *apierror.Error
				if !errors.As(err, &answer) || answer.Message != rejected.Message || !errors.Is(err, kernel.ErrForbidden) {
					t.Fatalf("a client is answered %+v, want the 403 %q", answer, rejected.Message)
				}
			} else {
				storekit.WantErr(t, err, tc.want)
			}
			storekit.Same(t, "no rejected progress", 0, calls)
			for _, record := range records {
				storekit.Same(t, "destination rejected before warm copy", false,
					storekit.Get[bool](t)(w.svc.Blobs.Exists(ctx, record.ColdBlobSHA256)))
			}
		})
	}
}

func rebindRestoreTestTarget(t *testing.T, w *world, u *artapi.ArchiveRestoreUnit, class repo.Class, pkg repo.PackageType) {
	t.Helper()
	cfg := *repo.Defaults(&repo.Config{Key: "ineligible", Class: class, PackageType: pkg, URL: "https://example.invalid/repo"})
	storekit.Must(t, w.db.Repos().Create(t.Context(), cfg))
	source := storekit.Get[model.SourceIdentity](t)(w.db.RemoteCache().Source(t.Context(), cfg.Key))
	u.Destinations[0].Repository, u.Destinations[0].Incarnation = cfg.Key, string(source.Repository)
}

func TestAccArchiveRestorePublicationRollsBackProgressAndRestoresStatistics(t *testing.T) {
	w, archived, unit, records := archivedRestoreUnit(t)
	ctx := t.Context()
	record := records[0]
	record.Stats = model.ItemStats{DownloadCount: 3, LastDownloaded: at, LastDownloadedBy: "archive-user"}
	storekit.Must(t, w.db.ArchivedItems().DeleteItem(ctx, record.ID))
	record = storekit.Get[model.ArchivedItem](t)(w.db.ArchivedItems().AddItem(ctx, record))
	records[0] = record
	unit.Files[0].ID = record.ID
	restorer := NewArchiveRestorer(w.db, w.svc, archived, nil)
	refusal := errors.New("restore worker lost the progress lease")
	entered := false
	err := restorer.RestoreArchiveUnit(ctx, unit, artapi.ArchiveRestoreChecks{
		Authorize: restoreAdmin,
		Record: func(ctx context.Context, target artapi.ArchiveRestoreDestination) error {
			entered = true
			it := storekit.Get[model.Item](t)(w.db.Items().Get(ctx, target.Repository, false, record.Item.FullPath()))
			stats := storekit.Get[model.ItemStats](t)(w.db.Items().Stats(ctx, it.ID))
			storekit.Same(t, "staged statistics share publication transaction", record.Stats, stats)
			return refusal
		},
	})
	storekit.WantErr(t, err, refusal)
	storekit.Same(t, "reached the final progress fence", true, entered)
	assertArchiveRestoreUnpublished(t, w, records)
	completed := 0
	assertArchiveRestoreRetry(t, w, archived, unit, records, archiveRestoreProgress(w, &completed))
	storekit.Same(t, "only successful attempt committed its progress", 1, completed)
	it := storekit.Get[model.Item](t)(w.db.Items().Get(ctx, w.loc.Key, false, record.Item.FullPath()))
	storekit.Same(t, "retried publication restored statistics", record.Stats,
		storekit.Get[model.ItemStats](t)(w.db.Items().Stats(ctx, it.ID)))
}

type failingRestoreItems struct {
	port.ItemStore
	afterWrite func(model.Item) error
}

func (s failingRestoreItems) Create(ctx context.Context, row model.Item) (model.Item, error) {
	it, err := s.ItemStore.Create(ctx, row)
	if err != nil {
		return it, err
	}
	return it, s.afterWrite(row)
}

type restoreItemStoreOverride struct {
	archiveStore
	items port.ItemStore
}

func (s restoreItemStoreOverride) Items() port.ItemStore { return s.items }

func TestAccArchiveRestoreRollsBackWhenItemCreationFails(t *testing.T) {
	for _, folder := range []bool{true, false} {
		label := "second file write"
		if folder {
			label = "parent folder write"
		}
		t.Run(label, func(t *testing.T) {
			w, archived, unit, records := archivedRestoreUnit(t)
			fault := errors.New("restore metadata write was refused")
			store := restoreItemStoreOverride{archiveStore: w.db, items: failingRestoreItems{
				ItemStore: w.db.Items(),
				afterWrite: func(row model.Item) error {
					if folder && row.Folder || !folder && row.Name == records[1].Item.Name {
						return fault
					}
					return nil
				},
			}}
			completed := 0
			checks := archiveRestoreProgress(w, &completed)
			err := NewArchiveRestorer(store, w.svc, archived, nil).RestoreArchiveUnit(t.Context(), unit, checks)
			storekit.WantErr(t, err, fault)
			storekit.Same(t, "failed write did not commit progress", 0, completed)
			assertArchiveRestoreUnpublished(t, w, records)
		})
	}
}

func TestAccArchiveRestoreRevalidatesArchivedRowsAndDestinationAfterStaging(t *testing.T) {
	for _, expire := range []bool{true, false} {
		label, want := "destination configuration changed", kernel.ErrConflict
		if expire {
			label, want = "archived record expires", kernel.ErrNotFound
		}
		t.Run(label, func(t *testing.T) {
			ctx := t.Context()
			w, archived, unit, records := archivedRestoreUnit(t)
			cold := &archiveOpenHook{Store: archived, sha: records[1].ColdBlobSHA256, hook: func(reader io.ReadSeekCloser) io.ReadSeekCloser {
				if expire {
					storekit.Must(t, w.db.Tx(ctx, func(ctx context.Context) error {
						if err := w.db.ArchivedItems().DeleteItem(ctx, records[0].ID); err != nil {
							return err
						}
						_, err := w.db.ColdBlobs().Unref(ctx, records[0].ColdBlobSHA256, 1)
						return err
					}))
				} else {
					cfg := w.loc
					cfg.Description = "changed while cold content was being read"
					storekit.Must(t, w.db.Repos().Update(ctx, cfg))
				}
				return reader
			}}
			completed := 0
			checks := archiveRestoreProgress(w, &completed)
			err := NewArchiveRestorer(w.db, w.svc, cold, nil).RestoreArchiveUnit(ctx, unit, checks)
			storekit.WantErr(t, err, want)
			storekit.Same(t, "verified second file reached staging before the refusal", true,
				storekit.Get[bool](t)(w.svc.Blobs.Exists(ctx, records[1].ColdBlobSHA256)))
			storekit.Same(t, "revalidation refusal did not commit progress", 0, completed)
			if expire {
				_, err := w.db.ArchivedItems().Item(ctx, records[0].ID)
				storekit.WantErr(t, err, kernel.ErrNotFound)
				_, err = w.db.Items().Get(ctx, w.loc.Key, false, records[0].Item.FullPath())
				storekit.WantErr(t, err, kernel.ErrNotFound)
				assertArchiveRestoreUnpublished(t, w, records[1:])
			} else {
				assertArchiveRestoreUnpublished(t, w, records)
			}
		})
	}
}

func TestAccArchiveRestoreKeepsOtherVersionsInDestinationPackage(t *testing.T) {
	ctx := t.Context()
	w, archived, unit, records := archivedRestoreUnit(t)
	index := w.db.Packages()
	pkg := storekit.Get[model.Package](t)(index.Ensure(ctx, model.Package{
		RepoKey: w.loc.Key, Name: records[0].PackageName, Type: w.loc.PackageType,
	}))
	another := storekit.Get[model.PackageVersion](t)(index.PutVersion(ctx, model.PackageVersion{
		PackageID: pkg.ID, Version: "2.0", Metadata: []byte(`{"original":true}`), Created: at,
	}))
	completed := 0
	assertArchiveRestoreRetry(t, w, archived, unit, records, archiveRestoreProgress(w, &completed))
	survivor := storekit.Get[model.PackageVersion](t)(index.Version(ctx, pkg.ID, another.Version))
	storekit.Same(t, "existing version kept its ID", another.ID, survivor.ID)
	storekit.Same(t, "existing version kept its metadata", another.Metadata, survivor.Metadata)
	storekit.Same(t, "existing version moved one position in the index", another.OrderKey+1, survivor.OrderKey)
}

func TestAccArchiveRestoreFallbackRechecksOriginal(t *testing.T) {
	for _, scenario := range []string{"occupied during staging", "denied despite occupancy", "replaced lifetime"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			w, archived, _, records := archivedRestoreUnit(t)
			cfg := *repo.Defaults(&repo.Config{Key: "fallback", Class: repo.Local, PackageType: w.loc.PackageType})
			storekit.Must(t, w.db.Repos().Create(ctx, cfg))
			admin := storekit.Get[context.Context](t)(restoreAdmin(ctx))
			restorer := NewArchiveRestorer(w.db, w.svc, archived, nil)
			plan := artapi.ArchiveRestorePlan{
				Original: true,
				Selection: artapi.ArchiveRestoreSelection{
					Paths: []artapi.ArchiveRestorePath{archiveRestoreTestPath(records[0])}, WholeVersion: true, MaxFiles: len(records),
				},
				Fallback: artapi.ArchiveRestoreLocation{Repository: cfg.Key, Prefix: "restore", Rule: "fallback"},
			}
			occupy := func() {
				storekit.Get[model.Item](t)(w.deploy(records[0].Item.FullPath(), "existing", kernel.Checksums{}))
			}
			if scenario == "denied despite occupancy" {
				occupy()
			}
			units := storekit.Get[[]artapi.ArchiveRestoreUnit](t)(planRestoreInTx(admin, w, restorer, plan))
			unit := units[0]
			storekit.Same(t, "admitted both repository lifetimes", 2, len(unit.Destinations))
			restored := ""
			checks := artapi.ArchiveRestoreChecks{
				Authorize: restoreAdmin,
				Record: func(_ context.Context, target artapi.ArchiveRestoreDestination) error {
					restored = target.Repository
					return nil
				},
			}
			switch scenario {
			case "occupied during staging":
				cold := &archiveOpenHook{Store: archived, sha: records[1].ColdBlobSHA256, hook: func(reader io.ReadSeekCloser) io.ReadSeekCloser {
					occupy()
					return reader
				}}
				storekit.WantErr(t, NewArchiveRestorer(w.db, w.svc, cold, nil).RestoreArchiveUnit(ctx, unit, checks), ErrExists)
				storekit.Same(t, "collision rolled back progress", "", restored)
				storekit.Must(t, restorer.RestoreArchiveUnit(ctx, unit, checks))
				storekit.Same(t, "retry selected admitted fallback", cfg.Key, restored)
				for _, row := range records {
					item := storekit.Get[model.Item](t)(w.db.Items().Get(ctx, cfg.Key, false, "restore/"+row.Item.FullPath()))
					storekit.Same(t, "fallback preserved file", row.Item.Actual, item.Actual)
				}
				_, err := w.db.Items().Get(ctx, w.loc.Key, false, records[1].Item.FullPath())
				storekit.WantErr(t, err, kernel.ErrNotFound)
			case "denied despite occupancy":
				checks.Authorize = func(ctx context.Context) (context.Context, error) {
					p := kernel.Principal{Name: "archive-admin", Admin: true, Password: true}
					d := &accessapitest.Decider{Admin: true, AllowsFunc: func(_ accessapi.ResourceType, r accessapi.Repo, _ string, _ accessapi.Actions) bool {
						return r.Key == cfg.Key
					}}
					return accessapi.WithCaller(ctx, p, d), nil
				}
				_, err := planRestoreInTx(storekit.Get[context.Context](t)(checks.Authorize(ctx)), w, restorer, plan)
				storekit.WantErr(t, err, kernel.ErrForbidden)
				storekit.WantErr(t, restorer.RestoreArchiveUnit(ctx, unit, checks), kernel.ErrForbidden)
			case "replaced lifetime":
				unit.Destinations[0].Incarnation = "retired"
				storekit.WantErr(t, restorer.RestoreArchiveUnit(ctx, unit, checks), kernel.ErrConflict)
			}
			if scenario != "occupied during staging" {
				storekit.Same(t, "fallback published no progress", "", restored)
				_, err := w.db.Items().Get(ctx, cfg.Key, false, "restore/"+records[0].Item.FullPath())
				storekit.WantErr(t, err, kernel.ErrNotFound)
			}
		})
	}
}

// TestAccArchiveRestorePlanResolvesManifests covers Smart Archiving restore
// references: a manifest name alone or as a path's last segment selects its
// whole version, and an unknown, expired, foreign-scope or repeated reference
// refuses the whole plan alike.
func TestAccArchiveRestorePlanResolvesManifests(t *testing.T) {
	w, archived, _, _ := archivedRestoreUnit(t)
	ctx := t.Context()
	admin := storekit.Get[context.Context](t)(restoreAdmin(ctx))
	restore := NewArchiveRestorer(w.db, w.svc, archived, nil)
	add := func(version, manifest string, project *model.ArchivedProject, expires time.Time, names ...string) []model.ArchivedItem {
		t.Helper()
		var rows []model.ArchivedItem
		for i, name := range names {
			row := model.ArchivedItem{
				Namespace: "ns", ExecutionID: 7, ArchivedAt: at, ExpiresAt: expires, Project: project,
				PackageType: string(w.loc.PackageType), PackageName: "restored-demo", PackageVersion: version,
				Item: model.Item{RepoKey: w.loc.Key, Path: "example/" + version, Name: name, Size: 1, Created: at},
			}
			if i == 0 {
				row.ManifestName = manifest
			}
			rows = append(rows, storekit.Get[model.ArchivedItem](t)(w.db.ArchivedItems().AddItem(ctx, row)))
		}
		return rows
	}
	global := add("2.0", "restored-demo-2.0-1.json", nil, time.Time{}, "a.bin", "b.bin")
	add("3.0", "restored-demo-3.0-1.json", &model.ArchivedProject{Key: "team", Incarnation: "life-1"}, time.Time{}, "c.bin")
	add("4.0", "restored-demo-4.0-1.json", nil, at.Add(-time.Hour), "d.bin")
	plan := func(scope artapi.ArchivedScope, limit int, whole bool, manifests ...string) ([]artapi.ArchiveRestoreUnit, error) {
		return planRestoreInTx(admin, w, restore, artapi.ArchiveRestorePlan{Original: true, Selection: artapi.ArchiveRestoreSelection{
			Manifests: manifests, Namespace: "ns", Scope: scope, WholeVersion: whole, MaxFiles: limit,
		}})
	}
	for _, reference := range []string{"restored-demo-2.0-1.json", "archived-packages-metadata/restored-demo/restored-demo-2.0-1.json"} {
		units := storekit.Get[[]artapi.ArchiveRestoreUnit](t)(plan(artapi.ArchivedScope{}, 10, true, reference))
		storekit.Same(t, "one whole version", 1, len(units))
		storekit.Same(t, "every file of the version", []int64{global[0].ID, global[1].ID},
			[]int64{units[0].Files[0].ID, units[0].Files[1].ID})
	}
	project := storekit.Get[[]artapi.ArchiveRestoreUnit](t)(plan(artapi.ArchivedScope{ProjectKey: "team", Incarnation: "life-1"}, 10, true,
		"restored-demo-3.0-1.json"))
	storekit.Same(t, "the project's own version", 1, len(project[0].Files))
	for name, refs := range map[string][]string{
		"unknown":          {"restored-demo-9.0-1.json"},
		"foreign scope":    {"restored-demo-3.0-1.json"},
		"expired":          {"restored-demo-4.0-1.json"},
		"repeated":         {"restored-demo-2.0-1.json", "x/restored-demo-2.0-1.json"},
		"path to a folder": {"restored-demo/"},
	} {
		units, err := plan(artapi.ArchivedScope{}, 10, true, refs...)
		storekit.WantErr(t, err, kernel.ErrInvalid)
		storekit.Same(t, name+" plans nothing", 0, len(units))
	}
	_, err := plan(artapi.ArchivedScope{ProjectKey: "team", Incarnation: "life-2"}, 10, true, "restored-demo-3.0-1.json")
	storekit.WantErr(t, err, kernel.ErrInvalid)
	_, err = plan(artapi.ArchivedScope{}, 10, false, "restored-demo-2.0-1.json")
	storekit.WantErr(t, err, kernel.ErrInvalid)
	_, err = plan(artapi.ArchivedScope{}, 1, true, "restored-demo-2.0-1.json")
	storekit.WantErr(t, err, artapi.ErrArchiveRestoreLimit)
	storekit.WantErr(t, err, kernel.ErrInvalid)
}
