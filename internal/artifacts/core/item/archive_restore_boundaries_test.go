package item

import (
	"context"
	"errors"
	"strings"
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
	"github.com/weaveplatform/artifactweave/internal/platform/blob/cold"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

type restoreBoundaryStore struct {
	archiveStore
	archived port.ArchivedItemStore
	repos    port.RepoStore
	remote   port.RemoteCacheStore
	blobs    port.BlobIndex
	packages port.PackageStore
	items    port.ItemStore
}

func restoreBoundaries(w *world) *restoreBoundaryStore {
	return &restoreBoundaryStore{
		archiveStore: w.db, archived: w.db.ArchivedItems(), repos: w.db.Repos(), remote: w.db.RemoteCache(),
		blobs: w.db.Blobs(), packages: w.db.Packages(), items: w.db.Items(),
	}
}

func (s *restoreBoundaryStore) ArchivedItems() port.ArchivedItemStore { return s.archived }
func (s *restoreBoundaryStore) Repos() port.RepoStore                 { return s.repos }
func (s *restoreBoundaryStore) RemoteCache() port.RemoteCacheStore    { return s.remote }
func (s *restoreBoundaryStore) Blobs() port.BlobIndex                 { return s.blobs }
func (s *restoreBoundaryStore) Packages() port.PackageStore           { return s.packages }
func (s *restoreBoundaryStore) Items() port.ItemStore                 { return s.items }

func TestAccArchiveRestoreBoundaryRejectsIncompleteExecution(t *testing.T) {
	w, archived, unit, records := archivedRestoreUnit(t)
	ctx := t.Context()
	completed := 0
	checks := archiveRestoreProgress(w, &completed)
	storekit.WantErr(t, NewArchiveRestorer(w.db, w.svc, nil, nil).RestoreArchiveUnit(ctx, unit, checks), artapi.ErrColdTierUnavailable)
	restorer := NewArchiveRestorer(w.db, w.svc, archived, nil)
	err := w.db.Tx(ctx, func(ctx context.Context) error {
		return restorer.RestoreArchiveUnit(ctx, unit, checks)
	})
	storekit.WantErr(t, err, kernel.ErrStore)
	storekit.WantErr(t, restorer.RestoreArchiveUnit(ctx, unit, artapi.ArchiveRestoreChecks{Authorize: restoreAdmin}), kernel.ErrInvalid)
	denied := checks
	denied.Authorize = func(ctx context.Context) (context.Context, error) { return ctx, kernel.ErrBadCredentials }
	storekit.WantErr(t, restorer.RestoreArchiveUnit(ctx, unit, denied), kernel.ErrBadCredentials)
	assertArchiveRestoreUnpublished(t, w, records)
	for _, file := range unit.Files {
		storekit.Same(t, "invalid execution never staged bytes", false, storekit.Get[bool](t)(w.svc.Blobs.Exists(ctx, file.SHA)))
	}
	storekit.Same(t, "no progress recorded", 0, completed)
}

func TestAccArchiveRestoreBoundaryTransferFencesDigest(t *testing.T) {
	w, archived, unit, records := archivedRestoreUnit(t)
	ctx := t.Context()
	source := NewArchiveRestoreSource(w.db, w.svc.Blobs, archived)
	storekit.WantErr(t, NewArchiveRestoreSource(w.db, w.svc.Blobs, nil).StageRestore(ctx, records[0].ID, unit.Files[0].SHA),
		artapi.ErrColdTierUnavailable)
	storekit.WantErr(t, w.db.Tx(ctx, func(ctx context.Context) error {
		return source.StageRestore(ctx, records[0].ID, unit.Files[0].SHA)
	}), kernel.ErrStore)
	storekit.WantErr(t, source.StageRestore(ctx, records[0].ID, unit.Files[1].SHA), kernel.ErrConflict)

	completed := 0
	checks := archiveRestoreProgress(w, &completed)
	transfer := cold.Transfers{Leases: w.db.Leases()}
	storekit.Must(t, transfer.With(ctx, unit.Files[1].SHA, func(ctx context.Context) error {
		err := NewArchiveRestorer(w.db, w.svc, archived, nil).RestoreArchiveUnit(ctx, unit, checks)
		storekit.WantErr(t, err, cold.ErrTransferBusy)
		return nil
	}))
	storekit.Same(t, "contended second digest did not stage", false, storekit.Get[bool](t)(w.svc.Blobs.Exists(ctx, unit.Files[1].SHA)))
	storekit.Same(t, "no partial progress", 0, completed)
	assertArchiveRestoreUnpublished(t, w, records)
	assertArchiveRestoreRetry(t, w, archived, unit, records, checks)
	storekit.Same(t, "released digest allows retry", 1, completed)
}

type restoreExpansionFault struct {
	port.ArchivedItemStore
	port.ArchivedRestoreReader
	rows []model.ArchivedItem
	err  error
}

func (r restoreExpansionFault) RestoreVersion(context.Context, port.ArchivedVersionKey, int64, int) ([]model.ArchivedItem, error) {
	return r.rows, r.err
}

func TestAccArchiveRestoreBoundaryRejectsIncompleteExpansion(t *testing.T) {
	w, archived, _, records := archivedRestoreUnit(t)
	ctx := storekit.Get[context.Context](t)(restoreAdmin(t.Context()))
	db := restoreBoundaries(w)
	items := w.db.ArchivedItems()
	request := artapi.ArchiveRestorePlan{Original: true, Selection: artapi.ArchiveRestoreSelection{
		Paths: []artapi.ArchiveRestorePath{archiveRestoreTestPath(records[0])}, WholeVersion: true, MaxFiles: 2,
	}}
	restorer := NewArchiveRestorer(db, w.svc, archived, nil)
	folder := records[1]
	folder.Item.Folder = true
	for _, tc := range []struct {
		name string
		rows []model.ArchivedItem
		read error
		want error
	}{
		{name: "read fails", read: errDown, want: errDown},
		{name: "version disappears", want: kernel.ErrNotFound},
		{name: "expansion includes a folder", rows: []model.ArchivedItem{records[0], folder}, want: kernel.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db.archived = restoreExpansionFault{items, items.(port.ArchivedRestoreReader), tc.rows, tc.read}
			units, err := planRestoreInTx(ctx, w, restorer, request)
			storekit.WantErr(t, err, tc.want)
			storekit.Same(t, "invalid expansion admits no partial unit", 0, len(units))
		})
	}
	db.archived = struct{ port.ArchivedItemStore }{items}
	_, err := planRestoreInTx(ctx, w, restorer, request)
	storekit.WantErr(t, err, kernel.ErrStore)

	db.archived = restoreExpansionFault{items, items.(port.ArchivedRestoreReader), []model.ArchivedItem{records[0], records[0], records[1]}, nil}
	units := storekit.Get[[]artapi.ArchiveRestoreUnit](t)(planRestoreInTx(ctx, w, restorer, request))
	storekit.Same(t, "repeated row does not count twice", 2, len(units[0].Files))
}

type restoreRepoLookupFault struct {
	port.RepoStore
	get, event error
	eventAfter int
	calls      int
}

func (r *restoreRepoLookupFault) Get(ctx context.Context, key string) (repo.Config, error) {
	if r.get != nil {
		return repo.Config{}, r.get
	}
	return r.RepoStore.Get(ctx, key)
}

func (r *restoreRepoLookupFault) EventContext(ctx context.Context, key string) (port.RepoEventContext, error) {
	r.calls++
	if r.event != nil && r.calls > r.eventAfter {
		return port.RepoEventContext{}, r.event
	}
	return r.RepoStore.EventContext(ctx, key)
}

type restoreLifetimeFault struct {
	port.RemoteCacheStore
	err error
}

func (r restoreLifetimeFault) Source(context.Context, string) (model.SourceIdentity, error) {
	return model.SourceIdentity{}, r.err
}

func TestAccArchiveRestoreBoundaryFallbackAdmission(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *world, model.ArchivedItem) accessapi.Projects
		want  error
	}{
		{name: "missing optional alternate"},
		{name: "alternate project cannot be read", want: errDown, setup: func(t *testing.T, w *world, _ model.ArchivedItem) accessapi.Projects {
			restoreAlternativeRepo(t, w, "alpha")
			return &accessapitest.Projects{IncarnationFunc: func(context.Context, string) (string, error) { return "", errDown }}
		}},
		{name: "occupied original and missing alternate", want: kernel.ErrNotFound, setup: func(t *testing.T, w *world, first model.ArchivedItem) accessapi.Projects {
			storekit.Get[model.Item](t)(w.deploy(first.Item.FullPath(), "occupied", kernel.Checksums{}))
			return nil
		}},
		{name: "both destinations occupied", want: ErrExists, setup: func(t *testing.T, w *world, first model.ArchivedItem) accessapi.Projects {
			storekit.Get[model.Item](t)(w.deploy(first.Item.FullPath(), "occupied", kernel.Checksums{}))
			cfg := restoreAlternativeRepo(t, w, "")
			_, err := w.svc.Deploy(t.Context(), Deploy{Target: Target{Repo: cfg, Path: first.Item.FullPath()}, Body: strings.NewReader("occupied")})
			storekit.Must(t, err)
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, archived, _, rows := archivedRestoreUnit(t)
			var projects accessapi.Projects
			if tc.setup != nil {
				projects = tc.setup(t, w, rows[0])
			}
			ctx := storekit.Get[context.Context](t)(restoreAdmin(t.Context()))
			plan := artapi.ArchiveRestorePlan{
				Original: true, Fallback: artapi.ArchiveRestoreLocation{Repository: "alternate", Rule: "fallback"},
				Selection: artapi.ArchiveRestoreSelection{Paths: []artapi.ArchiveRestorePath{archiveRestoreTestPath(rows[0])}, MaxFiles: 1},
			}
			units, err := planRestoreInTx(ctx, w, NewArchiveRestorer(w.db, w.svc, archived, projects), plan)
			if tc.want != nil {
				storekit.WantErr(t, err, tc.want)
				storekit.Same(t, "no partial destination plan", 0, len(units))
				return
			}
			storekit.Must(t, err)
			storekit.Same(t, "original remains the only pinned destination", w.loc.Key, units[0].Destinations[0].Repository)
			storekit.Same(t, "missing alternate is not pinned", 1, len(units[0].Destinations))
		})
	}
}

func restoreAlternativeRepo(t *testing.T, w *world, project string) repo.Config {
	t.Helper()
	cfg := *repo.Defaults(&repo.Config{Key: "alternate", Class: repo.Local, ProjectKey: project})
	storekit.Must(t, w.db.Repos().Create(t.Context(), cfg))
	return cfg
}

func TestAccArchiveRestoreBoundaryRejectsUnprovenLifetime(t *testing.T) {
	for _, label := range []string{"lifetime query failed", "repository query failed", "existing repository lacks lifetime", "project service absent", "project disappears before publication"} {
		t.Run(label, func(t *testing.T) {
			w, archived, unit, rows := archivedRestoreUnit(t)
			ctx := t.Context()
			db := restoreBoundaries(w)
			var projects accessapi.Projects
			want := error(errDown)
			switch label {
			case "lifetime query failed":
				db.remote = restoreLifetimeFault{db.remote, errDown}
			case "repository query failed":
				db.repos = &restoreRepoLookupFault{RepoStore: db.repos, get: errDown}
			case "existing repository lacks lifetime":
				db.remote = restoreLifetimeFault{db.remote, kernel.ErrNotFound}
				want = kernel.ErrStore
			default:
				w.loc.ProjectKey = "alpha"
				storekit.Must(t, w.db.Repos().Update(ctx, w.loc))
				unit.Destinations[0].ProjectKey, unit.Destinations[0].ProjectIncarnation = "alpha", "first"
				if label == "project service absent" {
					want = kernel.ErrStore
				} else {
					calls := 0
					projects = &accessapitest.Projects{IncarnationFunc: func(context.Context, string) (string, error) {
						calls++
						if calls > 1 {
							return "", errDown
						}
						return "first", nil
					}}
				}
			}
			completed := 0
			err := NewArchiveRestorer(db, w.svc, archived, projects).RestoreArchiveUnit(ctx, unit, archiveRestoreProgress(w, &completed))
			storekit.WantErr(t, err, want)
			storekit.Same(t, "unproven destination never publishes progress", 0, completed)
			assertArchiveRestoreUnpublished(t, w, rows)
		})
	}
}

type restoreMetadataFault struct {
	port.ItemStore
	properties, stats, get error
	parentCalls            int
	parentErrorAfter       int
}

func (s *restoreMetadataFault) SetProperties(ctx context.Context, id int64, props model.Properties, at time.Time) error {
	if err := s.ItemStore.SetProperties(ctx, id, props, at); err != nil {
		return err
	}
	return s.properties
}

func (s *restoreMetadataFault) PutStats(ctx context.Context, id int64, stats model.ItemStats) error {
	if err := s.ItemStore.PutStats(ctx, id, stats); err != nil {
		return err
	}
	return s.stats
}

func (s *restoreMetadataFault) Get(ctx context.Context, repo string, cached bool, path string) (model.Item, error) {
	if s.get != nil && path == "example" {
		s.parentCalls++
		if s.parentCalls > s.parentErrorAfter {
			if errors.Is(s.get, ErrExists) {
				return model.Item{Name: "example"}, nil
			}
			return model.Item{}, s.get
		}
	}
	return s.ItemStore.Get(ctx, repo, cached, path)
}

type restoreBlobFault struct {
	port.BlobIndex
	read, ref error
}

func (s restoreBlobFault) Get(ctx context.Context, sha string) (blob.Blob, error) {
	if s.read != nil {
		return blob.Blob{}, s.read
	}
	return s.BlobIndex.Get(ctx, sha)
}

func (s restoreBlobFault) Ref(ctx context.Context, b blob.Blob, n int64) (blob.Blob, error) {
	ref, err := s.BlobIndex.Ref(ctx, b, n)
	if err != nil {
		return ref, err
	}
	return ref, s.ref
}

type restorePackageFault struct {
	port.PackageStore
	operation string
}

func (s restorePackageFault) Find(ctx context.Context, repo, name string) (model.Package, error) {
	if s.operation == "lookup package" {
		return model.Package{}, errDown
	}
	return s.PackageStore.Find(ctx, repo, name)
}

func (s restorePackageFault) Version(ctx context.Context, id int64, name string) (model.PackageVersion, error) {
	if s.operation == "lookup version" {
		return model.PackageVersion{}, errDown
	}
	return s.PackageStore.Version(ctx, id, name)
}

func (s restorePackageFault) Ensure(ctx context.Context, p model.Package) (model.Package, error) {
	row, err := s.PackageStore.Ensure(ctx, p)
	if err == nil && s.operation == "create package" {
		err = errDown
	}
	return row, err
}

func (s restorePackageFault) PutVersion(ctx context.Context, v model.PackageVersion) (model.PackageVersion, error) {
	row, err := s.PackageStore.PutVersion(ctx, v)
	if err == nil && s.operation == "create version" {
		err = errDown
	}
	return row, err
}

func (s restorePackageFault) LinkFile(ctx context.Context, link model.VersionFile) error {
	err := s.PackageStore.LinkFile(ctx, link)
	if err == nil && s.operation == "link version file" {
		err = errDown
	}
	return err
}

func TestAccArchiveRestoreBoundaryMetadataFailureRollsBack(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*restoreBoundaryStore)
		want  error
	}{
		{"archive properties", func(s *restoreBoundaryStore) {
			s.items = &restoreMetadataFault{ItemStore: s.items, properties: errDown}
		}, errDown},
		{"archive stats", func(s *restoreBoundaryStore) { s.items = &restoreMetadataFault{ItemStore: s.items, stats: errDown} }, errDown},
		{"destination path lookup", func(s *restoreBoundaryStore) { s.items = &restoreMetadataFault{ItemStore: s.items, get: errDown} }, errDown},
		{"final parent lookup", func(s *restoreBoundaryStore) {
			s.items = &restoreMetadataFault{ItemStore: s.items, get: errDown, parentErrorAfter: 2}
		}, errDown},
		{"final parent occupied", func(s *restoreBoundaryStore) {
			s.items = &restoreMetadataFault{ItemStore: s.items, get: ErrExists, parentErrorAfter: 2}
		}, ErrExists},
		{"hot reference lookup", func(s *restoreBoundaryStore) { s.blobs = restoreBlobFault{BlobIndex: s.blobs, read: errDown} }, errDown},
		{"hot reference write", func(s *restoreBoundaryStore) { s.blobs = restoreBlobFault{BlobIndex: s.blobs, ref: errDown} }, errDown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, archived, unit, rows := archivedRestoreUnit(t)
			second := rows[1]
			second.Stats = model.ItemStats{DownloadCount: 2}
			storekit.Must(t, w.db.ArchivedItems().DeleteItem(t.Context(), second.ID))
			rows[1] = storekit.Get[model.ArchivedItem](t)(w.db.ArchivedItems().AddItem(t.Context(), second))
			unit.Files[1].ID = rows[1].ID
			db := restoreBoundaries(w)
			tc.setup(db)
			assertRestoreFailedAndRetry(t, w, db, archived, unit, rows, tc.want)
		})
	}
}

func TestAccArchiveRestoreBoundaryPackageFailureRollsBack(t *testing.T) {
	for _, op := range []string{"lookup package", "lookup version", "create package", "create version", "link version file"} {
		t.Run(op, func(t *testing.T) {
			w, archived, unit, rows := archivedRestoreUnit(t)
			db := restoreBoundaries(w)
			db.packages = restorePackageFault{db.packages, op}
			if op == "lookup version" {
				ctx := t.Context()
				pkg := storekit.Get[model.Package](t)(w.db.Packages().Ensure(ctx, model.Package{
					RepoKey: w.loc.Key, Name: rows[0].PackageName, Type: w.loc.PackageType,
				}))
				completed := 0
				err := NewArchiveRestorer(db, w.svc, archived, nil).RestoreArchiveUnit(ctx, unit, archiveRestoreProgress(w, &completed))
				storekit.WantErr(t, err, errDown)
				_, err = w.db.Packages().Version(ctx, pkg.ID, rows[0].PackageVersion)
				storekit.WantErr(t, err, kernel.ErrNotFound)
				storekit.Same(t, "existing package version lookup failure did not publish", 0, completed)
				assertArchiveRestoreRetry(t, w, archived, unit, rows, archiveRestoreProgress(w, &completed))
				return
			}
			assertRestoreFailedAndRetry(t, w, db, archived, unit, rows, errDown)
		})
	}
}

func TestAccArchiveRestoreBoundaryPublicationHookFailureRollsBack(t *testing.T) {
	for _, phase := range []string{"inspect", "deploy", "annotate", "artifact event", "property event"} {
		t.Run(phase, func(t *testing.T) {
			w, archived, unit, rows := archivedRestoreUnit(t)
			db := restoreBoundaries(w)
			hook := &recorder{calls: map[string]bool{}}
			switch phase {
			case "inspect":
				hook.inspectErr = errDown
			case "deploy":
				hook.deployed = func(_ context.Context, _ format.Env, row model.Item) error {
					if row.Name == rows[1].Item.Name {
						return errDown
					}
					return nil
				}
			case "annotate":
				hook.annotateErr = errDown
			case "artifact event":
				db.repos = &restoreRepoLookupFault{RepoStore: db.repos, event: errDown}
			case "property event":
				db.repos = &restoreRepoLookupFault{RepoStore: db.repos, event: errDown, eventAfter: 1}
			}
			w.svc.Formats = func(repo.PackageType) format.Handler { return hook }
			w.svc.Store = db
			completed := 0
			checks := archiveRestoreProgress(w, &completed)
			err := NewArchiveRestorer(db, w.svc, archived, nil).RestoreArchiveUnit(t.Context(), unit, checks)
			storekit.WantErr(t, err, errDown)
			storekit.Same(t, "failed callback did not settle progress", 0, completed)
			assertArchiveRestoreUnpublished(t, w, rows)
			w.svc.Store, w.svc.Formats = w.db, nil
			assertArchiveRestoreRetry(t, w, archived, unit, rows, checks)
		})
	}
}

func assertRestoreFailedAndRetry(
	t *testing.T, w *world, db archiveStore, archived blob.Store, unit artapi.ArchiveRestoreUnit, rows []model.ArchivedItem, cause error,
) {
	t.Helper()
	completed := 0
	checks := archiveRestoreProgress(w, &completed)
	err := NewArchiveRestorer(db, w.svc, archived, nil).RestoreArchiveUnit(t.Context(), unit, checks)
	storekit.WantErr(t, err, cause)
	storekit.Same(t, "failed transaction did not settle progress", 0, completed)
	assertArchiveRestoreUnpublished(t, w, rows)
	assertArchiveRestoreRetry(t, w, archived, unit, rows, checks)
	storekit.Same(t, "retry settled progress exactly once", 1, completed)
}

func TestAccArchiveRestoreBoundaryRejectsCollidingVersionMembers(t *testing.T) {
	w, archived, _, rows := archivedRestoreUnit(t)
	ctx := storekit.Get[context.Context](t)(restoreAdmin(t.Context()))
	db := restoreBoundaries(w)
	items := db.archived
	parent := rows[1]
	parent.Item.Path, parent.Item.Name = kernel.RootPath, "example"
	req := artapi.ArchiveRestorePlan{
		Original: true,
		Selection: artapi.ArchiveRestoreSelection{
			Paths: []artapi.ArchiveRestorePath{archiveRestoreTestPath(rows[0])}, WholeVersion: true, MaxFiles: 2,
		},
	}
	for _, ordered := range [][]model.ArchivedItem{{parent, rows[0]}, {rows[0], parent}} {
		db.archived = restoreExpansionFault{items, items.(port.ArchivedRestoreReader), ordered, nil}
		planner := NewArchiveRestorer(db, w.svc, archived, nil)
		units, err := planRestoreInTx(ctx, w, planner, req)
		storekit.WantErr(t, err, kernel.ErrInvalid)
		if !strings.Contains(err.Error(), "archive restore files have colliding destinations") {
			t.Fatalf("expected a file/folder collision, got %v", err)
		}
		storekit.Same(t, "no partial plan", 0, len(units))
	}
	assertArchiveRestoreUnpublished(t, w, rows)
}

func TestAccArchiveRestoreBoundaryRejectsCompetingArchiveOccurrences(t *testing.T) {
	w, archived, _, rows := archivedRestoreUnit(t)
	ctx := storekit.Get[context.Context](t)(restoreAdmin(t.Context()))
	other := rows[0]
	other.ExecutionID++
	other.Item.Name = "different.bin"
	other = storekit.Get[model.ArchivedItem](t)(w.db.ArchivedItems().AddItem(ctx, other))
	req := artapi.ArchiveRestorePlan{
		Original: true,
		Selection: artapi.ArchiveRestoreSelection{
			Paths:        []artapi.ArchiveRestorePath{archiveRestoreTestPath(rows[0]), archiveRestoreTestPath(other)},
			WholeVersion: true, MaxFiles: 3,
		},
	}
	units, err := planRestoreInTx(ctx, w, NewArchiveRestorer(w.db, w.svc, archived, nil), req)
	storekit.WantErr(t, err, kernel.ErrInvalid)
	if !strings.Contains(err.Error(), "colliding package versions") {
		t.Fatalf("expected a collision at the destination package version, got %v", err)
	}
	storekit.Same(t, "two archive occurrences cannot merge into one destination version", 0, len(units))
	assertArchiveRestoreUnpublished(t, w, rows)
}

type restoreRecordOverride struct {
	port.ArchivedItemStore
	row model.ArchivedItem
}

func (s restoreRecordOverride) Item(ctx context.Context, id int64) (model.ArchivedItem, error) {
	if id == s.row.ID {
		return s.row, nil
	}
	return s.ArchivedItemStore.Item(ctx, id)
}

func TestAccArchiveRestoreBoundaryRejectsSharedDigestSizeMismatch(t *testing.T) {
	w, archived, unit, rows := archivedRestoreUnit(t)
	db := restoreBoundaries(w)
	bad := rows[1]
	bad.Item.Actual = rows[0].Item.Actual
	bad.ColdBlobSHA256 = rows[0].ColdBlobSHA256
	bad.Item.Size = rows[0].Item.Size + 1
	db.archived = restoreRecordOverride{db.archived, bad}
	badUnit := unit
	badUnit.Files = []artapi.ArchiveRestoreFile{unit.Files[0], {ID: bad.ID, Size: bad.Item.Size, SHA: bad.ColdBlobSHA256}}
	completed := 0
	checks := archiveRestoreProgress(w, &completed)
	err := NewArchiveRestorer(db, w.svc, archived, nil).RestoreArchiveUnit(t.Context(), badUnit, checks)
	storekit.WantErr(t, err, kernel.ErrStore)
	if !strings.Contains(err.Error(), "inconsistent size") {
		t.Fatalf("expected inconsistent sizes for a verified digest, got %v", err)
	}
	assertArchiveRestoreUnpublished(t, w, rows)
	storekit.Same(t, "corrupt descriptor prevented package publication", 0, completed)
	assertArchiveRestoreRetry(t, w, archived, unit, rows, checks)
}

func TestUnitArchiveRestoreBoundaryPublicationRejectsCorruptPath(t *testing.T) {
	w, archived, _, rows := archivedRestoreUnit(t)
	restorer := archiveRestorer{store: w.db, items: w.svc, cold: archived}
	ctx := t.Context()
	err := w.db.Tx(ctx, func(ctx context.Context) error {
		_, err := restorer.createRestoredItem(ctx, stagedRestoreFile{
			record: rows[0],
			target: Target{Repo: w.loc, Path: "../outside.bin"},
		}, "restore-user", at)
		return err
	})
	storekit.WantErr(t, err, kernel.ErrInvalidItemPath)
	assertArchiveRestoreUnpublished(t, w, rows)
}
