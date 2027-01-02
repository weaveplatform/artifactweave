package access_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

type bindingSnapshotRepositories struct {
	artifactsapi.Repositories
	atRead  chan<- struct{}
	release <-chan struct{}
}

func (r bindingSnapshotRepositories) ProjectRepository(ctx context.Context, key string) (artifactsapi.ProjectRepository, error) {
	value, err := r.Repositories.ProjectRepository(ctx, key)
	if err != nil {
		return value, fmt.Errorf("read concurrent binding: %w", err)
	}
	close(r.atRead)
	select {
	case <-r.release:
		return value, nil
	case <-ctx.Done():
		return value, fmt.Errorf("wait for binding publication: %w", ctx.Err())
	}
}

type bindingDeleteRepositories struct {
	artifactsapi.Repositories
	listed *atomic.Int32
}

func (r bindingDeleteRepositories) List(ctx context.Context, filter artifactsapi.RepoFilter) ([]repo.Config, error) {
	values, err := r.Repositories.List(ctx, filter)
	if err != nil {
		return nil, fmt.Errorf("probe lifecycle repository snapshot: %w", err)
	}
	r.listed.Add(1)
	return values, nil
}

type bindingDeleteStore struct {
	harness.Store
	entered         *atomic.Bool
	callbackEntered *atomic.Bool
	reads           *atomic.Int32
}

func (s bindingDeleteStore) Tx(ctx context.Context, fn func(context.Context) error) error {
	s.entered.Store(true)
	if err := s.Store.Tx(ctx, func(ctx context.Context) error {
		s.callbackEntered.Store(true)
		return fn(ctx)
	}); err != nil {
		return fmt.Errorf("probe lifecycle transaction: %w", err)
	}
	return nil
}

func (s bindingDeleteStore) Projects() accesstest.ProjectStore {
	return bindingDeleteProjects{ProjectStore: s.Store.Projects(), reads: s.reads}
}

type bindingDeleteProjects struct {
	accesstest.ProjectStore
	reads *atomic.Int32
}

func (p bindingDeleteProjects) Get(ctx context.Context, key string) (accesstest.Project, error) {
	if err := ctx.Err(); err != nil {
		return accesstest.Project{}, fmt.Errorf("lifecycle read began after its deadline: %w", err)
	}
	p.reads.Add(1)
	value, err := p.ProjectStore.Get(ctx, key)
	if err != nil {
		return value, fmt.Errorf("probe lifecycle read: %w", err)
	}
	return value, nil
}

func projectRepositoryLifetime(t *testing.T, db harness.Store) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for _, key := range []string{"alpha", "beta"} {
		storekit.Must(t, db.Projects().Create(ctx, accesstest.Project{Key: key, DisplayName: key}))
	}
	const key = "existing-arbitrary-key"
	storekit.Must(t, db.Repos().Create(ctx, *repo.Defaults(&repo.Config{Key: key, Class: repo.Local, PackageType: repo.Generic})))
	repositories := support.Repositories(db)
	s := accesstest.ProjectAdministration(db, repositories)
	storekit.Must(t, s.AttachRepository(ctx, key, "alpha", false))
	storekit.Must(t, s.ShareRepository(ctx, key, "beta", false, accesstest.ShareReadOnly))
	before := storekit.Get[accesstest.ProjectAuthority](t)(db.Projects().Authority(ctx, "beta"))
	atRead, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	var running sync.WaitGroup
	defer func() { unblock(); cancel(); running.Wait() }()
	attacher := s
	attacher.Repositories = bindingSnapshotRepositories{Repositories: repositories, atRead: atRead, release: release}
	attached := make(chan error, 1)
	running.Go(func() { attached <- attacher.AttachRepository(ctx, key, "beta", true) })
	select {
	case <-atRead:
	case <-ctx.Done():
		t.Fatal("force attach never read the guarded repository snapshot")
	}
	var entered, callbackEntered atomic.Bool
	var reads, listed atomic.Int32
	deletingStore := bindingDeleteStore{Store: db, entered: &entered, callbackEntered: &callbackEntered, reads: &reads}
	deleter := accesstest.ProjectAdministration(deletingStore, bindingDeleteRepositories{
		Repositories: repositories, listed: &listed,
	})
	// Call deletion synchronously while attachment holds the snapshot. Its
	// deadline must expire before it can read canonical ownership. Recording
	// the actual transaction/read entry avoids a delayed second goroutine
	// turning this into a sequential test. Accounting takes the global project
	// guard before every root callback, so all backends must wait before the
	// deletion's lifecycle callback or its project/ownership reads can begin.
	blocked, stop := context.WithTimeout(ctx, time.Second)
	err := deleter.DeleteProject(blocked, "beta")
	ended := blocked.Err()
	stop()
	if err == nil || !errors.Is(ended, context.DeadlineExceeded) || !entered.Load() {
		t.Fatalf("concurrent deletion did not wait inside its transaction: entered=%t context=%v error=%v", entered.Load(), ended, err)
	}
	if callbackEntered.Load() || reads.Load() != 0 {
		t.Fatalf("deletion passed the held project guard: callback=%t project_reads=%d", callbackEntered.Load(), reads.Load())
	}
	if listed.Load() != 0 {
		t.Fatal("deletion read canonical ownership before acquiring the current project guard")
	}
	unblock()
	select {
	case err := <-attached:
		storekit.Must(t, err)
	case <-ctx.Done():
		t.Fatal("guarded attachment did not complete")
	}
	// The deletion that waited finds the repository the attachment gave the
	// project, and refuses.
	if err := s.DeleteProject(ctx, "beta"); err == nil ||
		!strings.Contains(err.Error(), "Project containing resources can't be removed: [repo/"+key+"]") {
		t.Fatalf("deletion of the project the repository was attached to: %v", err)
	}
	// One that arrives from the project's source instance is not refused, and
	// has to take the new ownership back itself.
	storekit.Must(t, s.RemoveProject(ctx, "beta"))
	storekit.Must(t, s.CreateProject(ctx, accesstest.Project{Key: "beta", DisplayName: "replacement"}))
	after := storekit.Get[accesstest.ProjectAuthority](t)(db.Projects().Authority(ctx, "beta"))
	if after.Incarnation == before.Incarnation {
		t.Fatal("the project was not recreated with a fresh lifetime")
	}
	configuration := storekit.Get[repo.Config](t)(db.Repos().Get(ctx, key))
	// DEV, which the attachment gave it, is global and stays (decision 0013).
	if configuration.ProjectKey != "" || len(configuration.Environments) != 1 || configuration.Environments[0] != "DEV" {
		t.Fatalf("recreated project inherited the obsolete canonical attachment: %+v", configuration)
	}
	status := storekit.Get[accesstest.RepositoryAssignment](t)(s.RepositoryStatus(ctx, key))
	if status.ProjectKey != "" || len(status.Environments) != 1 || status.Environments[0] != "DEV" || len(status.SharedWith) != 0 {
		t.Fatalf("Access status retained an obsolete owner or target share: %+v", status)
	}
}

func TestAccProjectRepositoryBindingLifetime(t *testing.T) {
	projectRepositoryLifetime(t, inmem.New())
}

func TestAccProjectRepositoryBindingSQLLifetime(t *testing.T) {
	projectRepositorySQL(t, projectRepositoryLifetime)
}

func projectRepositorySQL(t *testing.T, check func(*testing.T, harness.Store)) {
	t.Helper()
	keys, err := crypt.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	sqltest.RunModule(t, appsql.Modules(), func(s *dialect.Store) *appsql.Store { return appsql.New(s.DB(), s.Dialect(), keys) },
		func(t *testing.T, newStore func(*testing.T) *appsql.Store) { check(t, newStore(t)) }, sqltest.WithPostgres(), sqltest.WithKeyring(keys))
}
