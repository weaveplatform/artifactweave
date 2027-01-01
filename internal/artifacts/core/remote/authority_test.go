package remote_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var errAuthority = errors.New("injected authority fault")

// authorityStore fails reading any repository with get, when it is set.
type authorityStore struct {
	*inmem.Store
	get error
}

func (s authorityStore) Repos() port.RepoStore { return authorityRepos{s.Store.Repos(), s.get} }

type authorityRepos struct {
	port.RepoStore
	get error
}

func (r authorityRepos) Get(ctx context.Context, key string) (repo.Config, error) {
	if r.get != nil {
		return repo.Config{}, r.get
	}
	return r.RepoStore.Get(ctx, key) //nolint:wrapcheck // a test double
}

// authorityFixture is an Authority over a store holding one generic remote,
// with the access doubles a case changes. Its share checks pass: the
// share's own rules are artifacts/core/projectsource's.
type authorityFixture struct {
	*remote.Authority
	projects   *accessapitest.Projects
	authn      *accessapitest.Authenticator
	authorizer *accessapitest.Authorizer
	decider    *accessapitest.Decider
	share      error
	repo       repo.Config
	id         model.SourceIdentity
}

func newAuthority(t *testing.T, get error) *authorityFixture {
	t.Helper()
	st := inmem.New()
	c := *repo.Defaults(&repo.Config{
		Key: "remote", Class: repo.Remote, PackageType: repo.Generic,
		URL: "https://repo.example.com/files/",
	})
	if err := st.Repos().Create(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	id, err := st.RemoteCache().Source(t.Context(), c.Key)
	if err != nil {
		t.Fatal(err)
	}
	f := &authorityFixture{
		projects: &accessapitest.Projects{}, authn: &accessapitest.Authenticator{},
		decider: &accessapitest.Decider{Admin: true}, repo: c, id: id,
	}
	f.authorizer = &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
		return f.decider, nil
	}}
	f.Authority = &remote.Authority{
		Access: accessapi.API{Projects: f.projects, Authenticator: f.authn, Authorizer: f.authorizer},
		Store:  authorityStore{Store: st, get: get},
		Narrow: func(_ context.Context, _ kernel.Principal, d accessapi.Decider) (accessapi.Decider, error) {
			return d, nil
		},
		CheckShare: func(context.Context, source.Request, source.Permit) error { return f.share },
		StoreFault: func(err error) error {
			if errors.Is(err, kernel.ErrStore) {
				return err
			}
			return nil
		},
	}
	return f
}

// The guard is the projects guard under the authority's own text, and a
// server without projects has none to take.
func TestUnitAuthorityGuardTakesTheProjectsGuard(t *testing.T) {
	f := newAuthority(t, nil)
	if err := f.Guard(t.Context()); err != nil {
		t.Fatalf("Guard = %v, want nil", err)
	}
	f.projects.Err = errAuthority
	if err := f.Guard(t.Context()); !errors.Is(err, errAuthority) ||
		err.Error() != "artifact current authority: injected authority fault" {
		t.Errorf("Guard = %v, want the guard's error under \"artifact current authority\"", err)
	}
	f.Access.Projects = nil
	if err := f.Guard(t.Context()); err != nil {
		t.Errorf("Guard without projects = %v, want nil", err)
	}
}

// Revalidate asks the caller's Read on the path the resource names its
// permission by: the repository root, a folder, or the file a checksum
// request stands for; and it refuses a caller who no longer resolves or
// may not read, a share that no longer stands and a superseded source.
func TestUnitAuthorityRevalidateAsksTheResourcesPermissionPath(t *testing.T) {
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "reader"})
	registry := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "reader", Registry: &kernel.RegistryAccess{}})
	for _, tc := range []struct {
		name     string
		ctx      context.Context
		resource source.Resource
		change   func(*authorityFixture)
		registry bool
		// asked is the path and whether the folder question was put.
		asked  string
		folder bool
		want   error
	}{
		{name: "file", ctx: ctx, resource: source.Resource{Path: "a/b.txt"}, asked: "a/b.txt"},
		{name: "holder", ctx: ctx, resource: source.Resource{Path: "a/b.txt", HolderPath: "c/m.json"}, asked: "c/m.json"},
		{name: "root", ctx: ctx, resource: source.Resource{Path: "a/b.txt", PermissionRoot: true}},
		{
			name: "folder", ctx: ctx, asked: "a", folder: true,
			resource: source.Resource{Path: "a/b.txt", PermissionFolder: true, PermissionPath: "a"},
		},
		{name: "checksum", ctx: ctx, resource: source.Resource{Path: "a/b.txt.sha1", ChecksumOnly: true}, asked: "a/b.txt"},
		{
			name: "checksum of nothing", ctx: ctx, want: source.ErrInvalidRequest,
			resource: source.Resource{Path: "a/b.txt", ChecksumOnly: true},
		},
		{
			name: "registry credential", ctx: registry, registry: true, asked: "a/b.txt",
			resource: source.Resource{Path: "a/b.txt"},
			change: func(f *authorityFixture) {
				f.authn.CurrentFunc = func(context.Context, kernel.Principal) (kernel.Principal, error) {
					return kernel.Principal{}, errAuthority
				}
			},
		},
		{
			name: "registry credential revoked", ctx: registry, registry: true, want: source.ErrDenied,
			resource: source.Resource{Path: "a/b.txt"},
			change: func(f *authorityFixture) {
				f.authn.CurrentRegistryFunc = func(context.Context, kernel.Principal) (kernel.Principal, error) {
					return kernel.Principal{}, errAuthority
				}
			},
		},
		{
			name: "read refused", ctx: ctx, resource: source.Resource{Path: "a/b.txt"}, want: source.ErrDenied,
			asked:  "a/b.txt",
			change: func(f *authorityFixture) { f.decider.Admin = false },
		},
		{
			name: "share lost", ctx: ctx, resource: source.Resource{Path: "a/b.txt"}, want: source.ErrDenied,
			asked:  "a/b.txt",
			change: func(f *authorityFixture) { f.share = source.ErrDenied },
		},
		{
			name: "guard refused", ctx: ctx, resource: source.Resource{Path: "a/b.txt"}, want: errAuthority,
			change: func(f *authorityFixture) { f.projects.Err = errAuthority },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAuthority(t, nil)
			var asked string
			var folder, put bool
			allowed := func(_ accessapi.ResourceType, r accessapi.Repo, path string, want accessapi.Actions) bool {
				if r.Key != f.repo.Key || want != accessapi.ActionRead {
					t.Errorf("asked %v on %q, want Read on %q", want, r.Key, f.repo.Key)
				}
				asked, put = path, true
				return f.decider.Admin
			}
			f.decider.AllowsFunc = allowed
			f.decider.AllowsFolderFunc = func(rt accessapi.ResourceType, r accessapi.Repo, path string, want accessapi.Actions) bool {
				folder = true
				return allowed(rt, r, path, want)
			}
			if tc.change != nil {
				tc.change(f)
			}
			q := source.Request{Repo: f.repo, Resource: tc.resource}
			err := f.Revalidate(tc.ctx, q, source.Permit{Identity: f.id}, tc.registry, false)
			if !errors.Is(err, tc.want) || tc.want == nil && err != nil {
				t.Fatalf("Revalidate = %v, want %v", err, tc.want)
			}
			if asked != tc.asked || folder != tc.folder {
				t.Errorf("asked %q (folder %v, put %v), want %q (folder %v)", asked, folder, put, tc.asked, tc.folder)
			}
		})
	}
}

// Identity supersedes a read whose repository cannot be read, except in
// the fence, where a statement the store failed to run is the server's
// fault while the request is live; CheckCurrent applies the same rule to
// the options it reads, and compares their revision.
func TestUnitAuthorityFenceTellsAStoreFaultFromASupersededRead(t *testing.T) {
	stored := fmt.Errorf("sqlite: get: %w", errors.Join(kernel.ErrStore, errAuthority))
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "reader"})
	ended, cancel := context.WithCancel(ctx)
	cancel()
	isFault := func(err error) bool {
		var fault *item.StorageFault
		return errors.As(err, &fault) && errors.Is(err, kernel.ErrStore)
	}

	f := newAuthority(t, stored)
	if _, err := f.Identity(ctx, f.repo, false); !errors.Is(err, source.ErrSuperseded) {
		t.Errorf("Identity outside the fence = %v, want ErrSuperseded", err)
	}
	if _, err := f.Identity(ctx, f.repo, true); !isFault(err) {
		t.Errorf("Identity in the fence = %v, want the store's fault", err)
	}
	if _, err := f.Identity(ended, f.repo, true); !errors.Is(err, source.ErrSuperseded) {
		t.Errorf("Identity in the fence, ended = %v, want ErrSuperseded", err)
	}
	if _, err := newAuthority(t, errAuthority).Identity(ctx, f.repo, true); !errors.Is(err, source.ErrSuperseded) {
		t.Errorf("Identity in the fence, no statement failure = %v, want ErrSuperseded", err)
	}

	f = newAuthority(t, nil)
	q := source.Request{Repo: f.repo, Resource: source.Resource{Path: "a/b.txt"}}
	permit := source.Permit{Identity: f.id}
	var optionsErr error
	check := f.CheckCurrent(func(context.Context, repo.Config) (remote.Options, error) {
		return remote.Options{Revision: "current"}, optionsErr
	}, false)
	if err := check(ctx, nil, q, permit, "current"); err != nil {
		t.Fatalf("CheckCurrent at the current revision = %v, want nil", err)
	}
	if err := check(ctx, nil, q, permit, "earlier"); !errors.Is(err, source.ErrSuperseded) {
		t.Errorf("CheckCurrent at an earlier revision = %v, want ErrSuperseded", err)
	}
	if err := check(ctx, nil, q, source.Permit{}, "current"); !errors.Is(err, source.ErrSuperseded) {
		t.Errorf("CheckCurrent under another identity = %v, want ErrSuperseded", err)
	}
	optionsErr = stored
	if err := check(ctx, nil, q, permit, "current"); !isFault(err) {
		t.Errorf("CheckCurrent, options statement failure = %v, want the store's fault", err)
	}
	optionsErr = errAuthority
	if err := check(ctx, nil, q, permit, "current"); !errors.Is(err, source.ErrSuperseded) {
		t.Errorf("CheckCurrent, options unreadable = %v, want ErrSuperseded", err)
	}
}
