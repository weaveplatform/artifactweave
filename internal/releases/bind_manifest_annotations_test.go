package releases

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// unread is a store whose versions cannot be read.
type unread struct{ port.Store }

func (s unread) Versions() port.VersionStore { return unreadVersions{s.Store.Versions()} }

type unreadVersions struct{ port.VersionStore }

func (unreadVersions) Get(context.Context, model.VersionKey) (model.Version, error) {
	return model.Version{}, errors.New("the store is unavailable")
}

// TestUnitManifestAnnotationsBinding: a property change on a version's
// signed statement needs Read by the request's decider, a version that is
// recorded and COMPLETED, and Annotate by the caller's authority as it is
// now, asked in that order; the module hands the artifacts module this
// decision over its own store, and both modules name the same file.
func TestUnitManifestAnnotationsBinding(t *testing.T) {
	db := inmem.New()
	k := model.VersionKey{Repository: model.DefaultRepository, Name: "app", Version: "1.0.0"}
	started := model.VersionKey{Repository: model.DefaultRepository, Name: "app", Version: "2.0.0"}
	failed := model.VersionKey{Repository: model.DefaultRepository, Name: "app", Version: "bad"}
	draft := model.VersionKey{Repository: model.DefaultRepository, Name: "app", Version: "next"}
	for key, status := range map[model.VersionKey]model.VersionStatus{
		k: model.VersionCompleted, started: model.VersionStarted, failed: model.VersionFailed, draft: model.VersionDraft,
	} {
		if err := db.Versions().Create(t.Context(), model.Version{
			Key: key, Origin: model.BundleSource, Status: status, ReleaseStatus: model.PreRelease,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// now is what the caller holds when the change is written; the
	// request's decider is the one the context carries.
	now := &accessapitest.Decider{Admin: true}
	binding := bundlev2.ManifestAnnotations{Store: db, Authority: authority.Authority{
		Authenticator: &accessapitest.Authenticator{},
		Authorizer: &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
			return now, nil
		}},
	}}
	as := func(d *accessapitest.Decider) context.Context {
		return accessapi.WithCaller(t.Context(), kernel.Principal{Name: "alice"}, d)
	}
	admitted := as(&accessapitest.Decider{Admin: true})
	ask := func(ctx context.Context, key model.VersionKey) error {
		return binding.AllowAnnotation(ctx, key.Repository, key.Name, key.Version)
	}

	if err := ask(admitted, k); err != nil {
		t.Fatalf("a caller who may annotate a completed version: %v", err)
	}
	// Without Read the answer is the same for every version.
	for _, key := range []model.VersionKey{k, started, failed, draft, {Repository: k.Repository, Name: "app", Version: "9"}} {
		if err := ask(as(&accessapitest.Decider{}), key); !errors.Is(err, kernel.ErrForbidden) {
			t.Fatalf("a caller without Read on %s: %v", key, err)
		}
	}
	if err := ask(t.Context(), k); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("a request without a decider: %v", err)
	}
	// A FAILED version and a draft have no signed statement.
	for _, key := range []model.VersionKey{{Repository: k.Repository, Name: "app", Version: "9"}, failed, draft} {
		if err := ask(admitted, key); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("%s, which has no statement: %v", key, err)
		}
	}
	var typed *apierror.Error
	if err := ask(admitted, started); !errors.As(err, &typed) || typed.Status != http.StatusBadRequest ||
		typed.Message != "Properties can be set only on a completed Release Bundle version" {
		t.Fatalf("a version that is not completed: %v", err)
	}
	// The permission was taken away after the request was admitted.
	now.Admin = false
	if err := ask(admitted, k); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("a caller who may no longer annotate: %v", err)
	}
	// A version that is not completed is refused before the permission is
	// asked again, and an unknown one stays unknown.
	if err := ask(admitted, started); !errors.As(err, &typed) || typed.Status != http.StatusBadRequest {
		t.Fatalf("a version that is not completed, for a caller who may no longer annotate: %v", err)
	}
	now.Admin = true

	binding.Store = unread{db}
	if err := ask(admitted, k); err == nil || errors.As(err, &typed) || errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a store that fails: %v", err)
	}

	m, err := New(t.Context(), Deps{Store: db, Access: accesstest.New(t).API()})
	if err != nil {
		t.Fatal(err)
	}
	bound, ok := m.ManifestAnnotations().(bundlev2.ManifestAnnotations)
	if !ok || bound.Store == nil || bound.Authority.Authorizer == nil {
		t.Fatalf("the module's binding is %+v", m.ManifestAnnotations())
	}
	if name, version, ok := artifactsapi.ManifestOf(k.Repository, k.ManifestPath()); !ok || name != k.Name || version != k.Version {
		t.Fatalf("the artifacts module reads %s as %q %q, %t", k.ManifestPath(), name, version, ok)
	}
}
