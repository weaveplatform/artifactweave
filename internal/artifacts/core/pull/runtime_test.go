package pull_test

import (
	"context"
	"errors"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/projectsource"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/pull"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// current returns a read service as the module's accessors do: the value
// held when the runtime asks, not when it was built.
func current(service **source.Service) func() *source.Service {
	return func() *source.Service { return *service }
}

func TestUnitPullBindingRefreshesCurrentCallerAndRefusesUnusableRepositories(t *testing.T) {
	for _, mode := range []string{"remote", "unopened", "alias", "project-revoked", "credential-revoked", "anonymous", "registry caller", "missing access contracts", "authorizer failed", "missing", "denied", "local", "unshared"} {
		t.Run(mode, func(t *testing.T) {
			db := inmem.New()
			config := *repo.Defaults(&repo.Config{Key: "remote", Class: repo.Remote, PackageType: repo.Generic, URL: "https://upstream.example/artifactory/source"})
			if mode == "local" {
				config.Class = repo.Local
			}
			if mode == "unshared" {
				// What the module's store says of a remote whose share is gone.
				config.Withheld = true
			}
			if err := db.Repos().Create(t.Context(), config); err != nil {
				t.Fatal(err)
			}
			projects, authn := &accessapitest.Projects{}, &accessapitest.Authenticator{}
			authorizer := &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
				return &accessapitest.Decider{Admin: mode != "denied"}, nil
			}}
			remoteSources := &source.Service{}
			authority := &remote.Authority{
				Access: accessapi.API{Projects: projects, Authenticator: authn, Authorizer: authorizer}, Store: db,
				Narrow: projectsource.Shares{Projects: projects, Store: db}.Narrow,
			}
			m := pull.Runtime{Store: db, Remote: current(&remoteSources), Guard: authority.Guard, Caller: authority.ContentCaller}
			ctx := accessapi.WithCaller(t.Context(), kernel.Principal{Name: "current-reader", TokenID: "verified-reference"}, nil)
			key, want := "remote", error(nil)
			switch mode {
			case "anonymous":
				ctx, want = t.Context(), kernel.ErrUnauthenticated
			case "registry caller":
				ctx = accessapi.WithCaller(t.Context(), kernel.Principal{Name: "registry", TokenID: "verified-reference", Registry: &kernel.RegistryAccess{}}, nil)
				want = kernel.ErrForbidden
			case "missing access contracts":
				authority.Access.Authenticator, want = nil, kernel.ErrStore
			case "authorizer failed":
				authorizer.DecideFunc = func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) { return nil, kernel.ErrStore }
				want = kernel.ErrStore
			case "unopened":
				remoteSources, want = nil, source.ErrUnavailable
			case "alias":
				key, want = "remote-cache", source.ErrInvalidRequest
			case "project-revoked":
				projects.Err, want = kernel.ErrForbidden, kernel.ErrForbidden
			case "credential-revoked":
				authn.CurrentFunc = func(context.Context, kernel.Principal) (kernel.Principal, error) {
					return kernel.Principal{}, kernel.ErrBadCredentials
				}
				want = kernel.ErrBadCredentials
			case "missing":
				key, want = "missing", kernel.ErrNotFound
			case "denied", "unshared":
				want = kernel.ErrForbidden
			case "local":
				want = source.ErrInvalidRequest
			}
			svc, request, err := m.Open(ctx, key, "selected")
			if want == nil {
				if err != nil || svc != remoteSources || request.Repo.Key != key || request.Subject.Name != "current-reader" || request.Access == nil {
					t.Fatal("current caller/configuration were not bound", err)
				}
			} else if !errors.Is(err, want) || svc != nil || request.Repo.Key != "" {
				t.Fatal("refused owner binding exposed usable configuration", err)
			}
		})
	}
}

type pullPresencePeer struct {
	pull.Peer
	present bool
	err     error
}

func (p pullPresencePeer) Absent(context.Context, string) (bool, error) { return !p.present, p.err }

func TestUnitNativePullCannotInferRegistryAbsenceFromUnavailableStorageOrRuntime(t *testing.T) {
	for _, mode := range []string{"storage-error", "present", "no-registry-runtime", "wrong-registry-backend", "registry probe refused", "transaction"} {
		t.Run(mode, func(t *testing.T) {
			db := inmem.New()
			var registrySources *source.Service
			peer := pullPresencePeer{present: mode == "present"}
			if mode == "storage-error" {
				peer.err = kernel.ErrStore
			}
			if mode == "wrong-registry-backend" || mode == "transaction" {
				registrySources = &source.Service{}
			}
			if mode == "registry probe refused" {
				registrySources = &source.Service{HTTP: &docker.RegistryContent{}}
			}
			p := pull.NativePeer{Peer: peer, Registry: current(&registrySources), InTx: db.InTx}
			check := func(ctx context.Context) error {
				absent, err := p.Absent(ctx, "image/latest/manifest.json")
				if mode == "present" {
					if absent || err != nil {
						t.Fatal("storage presence became registry absence", err)
					}
				} else if absent || err == nil {
					t.Fatal("unavailable registry authority became confirmed absence", err)
				}
				return nil
			}
			if mode == "transaction" {
				if err := db.Tx(t.Context(), check); err != nil {
					t.Fatal(err)
				}
			} else if err := check(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestUnitPullRuntimeRefusesUnsupportedNativeFiles(t *testing.T) {
	var unopened *source.Service
	m := pull.Runtime{Remote: current(&unopened), Registry: current(&unopened)}
	if _, err := m.Read(t.Context(), source.Request{}); !errors.Is(err, source.ErrUnavailable) {
		t.Fatal(err)
	}
	q := source.Request{Repo: repo.Config{Class: repo.Remote, PackageType: repo.Docker}}
	q.Resource.Path = "unknown-file"
	if _, err := m.Read(t.Context(), q); !errors.Is(err, source.ErrUnsupported) {
		t.Fatal(err)
	}
	q.Resource.Path = "image/latest/manifest.json"
	if _, err := m.Read(t.Context(), q); !errors.Is(err, source.ErrUnavailable) {
		t.Fatal(err)
	}
}
