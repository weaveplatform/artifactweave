package scim

import (
	"context"
	"errors"
	"fmt"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/access/core/authz"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/project"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

type noRepositories struct{}

func (noRepositories) ProjectRepositories(context.Context, string, kernel.Page) ([]artifactsapi.ProjectRepository, string, error) {
	return nil, "", nil
}

// realAuthorizer evaluates with the module's evaluator over a store that
// holds the project alpha, so the answers are the ones a request gets: a
// double that answered System itself would prove only the double.
func realAuthorizer(t *testing.T) (*accessapitest.Authorizer, string) {
	t.Helper()
	db := inmem.New()
	if err := db.Projects().Create(t.Context(), model.Project{Key: "alpha"}); err != nil {
		t.Fatal(err)
	}
	authority, err := db.Projects().Authority(t.Context(), "alpha")
	if err != nil {
		t.Fatal(err)
	}
	src := authz.Sources{
		Permissions: db.Permissions(), Groups: db.Groups(), Projects: db.Projects(),
		Roles: project.Service{Store: db}, Repositories: noRepositories{},
	}
	return &accessapitest.Authorizer{
		DecideFunc: func(ctx context.Context, s accessapi.Subject, anonymous bool) (accessapi.Decider, error) {
			src := src
			src.AnonymousEnabled = anonymous
			d, err := authz.New(ctx, src, s)
			if err != nil {
				return nil, err
			}
			return authz.AsAPI(d), nil
		},
	}, string(authority.Incarnation)
}

func scoped(t *testing.T, scope string) kernel.Principal {
	t.Helper()
	sc, err := kernel.ParseScope(scope)
	if err != nil {
		t.Fatal(err)
	}
	return kernel.Principal{Name: "svc", IsTokenAuthenticated: true, Scope: sc}
}

// TestUnitSCIMAuthority: Check and Recheck admit exactly an administrator or
// a token whose scope covers the wanted action on the identities area
// (research 45 SR-02, P22 ruling R1). Each action is its own: a write scope
// does not read. A project-bound token is refused whatever its scope names,
// and Recheck refuses a credential that no longer holds.
func TestUnitSCIMAuthority(t *testing.T) {
	const (
		rd = kernel.ScopeRead
		wr = kernel.ScopeWrite
		dl = kernel.ScopeDelete
	)
	az, incarnation := realAuthorizer(t)
	// Bound to a project that still exists: the evaluator accepts the token
	// and System refuses it, which is the case to prove.
	bound := scoped(t, "system:identities:r,w,d")
	bound.TokenProject, bound.ProjectIncarnations = "alpha", map[string]string{"alpha": incarnation}
	cases := []struct {
		name   string
		p      kernel.Principal
		admits []kernel.ScopeActions
	}{
		{"administrator", kernel.Principal{Name: "admin", Admin: true}, []kernel.ScopeActions{rd, wr, dl}},
		{"read only", scoped(t, "system:identities:r"), []kernel.ScopeActions{rd}},
		{"write only", scoped(t, "system:identities:w"), []kernel.ScopeActions{wr}},
		{"delete only", scoped(t, "system:identities:d"), []kernel.ScopeActions{dl}},
		{"all three", scoped(t, "system:identities:r,w,d"), []kernel.ScopeActions{rd, wr, dl}},
		{"another area", scoped(t, "system:metrics:r"), nil},
		{"user scope", scoped(t, "applied-permissions/user"), nil},
		{"no token", kernel.Principal{Name: "dev"}, nil},
		{"project-bound token", bound, nil},
	}
	a := Authority{Auth: &accessapitest.Authenticator{}, Authorizer: az}
	for _, c := range cases {
		for _, want := range []kernel.ScopeActions{rd, wr, dl} {
			admitted := false
			for _, ok := range c.admits {
				admitted = admitted || ok == want
			}
			ctx := kernel.WithPrincipal(t.Context(), c.p)
			check := func(step string, err error) {
				t.Helper()
				if admitted && err != nil {
					t.Errorf("%s, %s %v: %v, want admitted", c.name, step, want, err)
				}
				if !admitted && !errors.Is(err, kernel.ErrForbidden) {
					t.Errorf("%s, %s %v: %v, want ErrForbidden", c.name, step, want, err)
				}
			}
			check("Check", a.Check(ctx, want))
			check("Recheck", a.Recheck(ctx, want))
			// The router's decider is the one Check reads when it is there.
			d, err := az.For(ctx, c.p)
			if err != nil {
				t.Fatal(err)
			}
			check("Check with the request's decider", a.Check(accessapi.WithDecider(ctx, d), want))
		}
	}

	t.Run("no caller", func(t *testing.T) {
		for _, ctx := range []context.Context{
			t.Context(),
			kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "anonymous", Anonymous: true}),
		} {
			if err := a.Check(ctx, rd); !errors.Is(err, kernel.ErrUnauthenticated) {
				t.Errorf("Check: %v, want ErrUnauthenticated", err)
			}
			if err := a.Recheck(ctx, rd); !errors.Is(err, kernel.ErrUnauthenticated) {
				t.Errorf("Recheck: %v, want ErrUnauthenticated", err)
			}
		}
	})

	t.Run("nil binding", func(t *testing.T) {
		ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
		for _, broken := range []Authority{{}, {Auth: &accessapitest.Authenticator{}}, {Authorizer: az}} {
			if err := broken.Check(ctx, rd); !errors.Is(err, kernel.ErrStore) {
				t.Errorf("Check: %v, want ErrStore", err)
			}
			if err := broken.Recheck(ctx, rd); !errors.Is(err, kernel.ErrStore) {
				t.Errorf("Recheck: %v, want ErrStore", err)
			}
		}
	})

	t.Run("a nil decider admits nobody", func(t *testing.T) {
		if err := admit(nil, rd); !errors.Is(err, kernel.ErrForbidden) {
			t.Errorf("admit(nil): %v, want ErrForbidden", err)
		}
	})

	t.Run("revoked after admission", func(t *testing.T) {
		p := scoped(t, "system:identities:w")
		ctx := kernel.WithPrincipal(t.Context(), p)
		revoked := Authority{Authorizer: az, Auth: &accessapitest.Authenticator{
			CurrentFunc: func(context.Context, kernel.Principal) (kernel.Principal, error) {
				return kernel.Principal{}, kernel.ErrBadCredentials
			},
		}}
		if err := revoked.Check(ctx, wr); err != nil {
			t.Fatalf("Check: %v, want admitted: it reads no current state", err)
		}
		if err := revoked.Recheck(ctx, wr); !errors.Is(err, kernel.ErrBadCredentials) {
			t.Errorf("Recheck: %v, want ErrBadCredentials", err)
		}
	})

	t.Run("credential deleted after admission", func(t *testing.T) {
		// The authenticator reports a deleted token, or a deleted user, as
		// not found. Recheck answers it as bad credentials: a handler would
		// read a not-found as its own resource missing.
		ctx := kernel.WithPrincipal(t.Context(), scoped(t, "system:identities:w"))
		deleted := Authority{Authorizer: az, Auth: &accessapitest.Authenticator{
			CurrentFunc: func(context.Context, kernel.Principal) (kernel.Principal, error) {
				return kernel.Principal{}, fmt.Errorf("auth: current token: %w", kernel.ErrNotFound)
			},
		}}
		err := deleted.Recheck(ctx, wr)
		if !errors.Is(err, kernel.ErrBadCredentials) || errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("Recheck: %v, want ErrBadCredentials and no ErrNotFound", err)
		}
	})

	t.Run("scope lost after admission", func(t *testing.T) {
		// The decider in the context still admits; Recheck must not read it.
		p := scoped(t, "system:identities:w")
		ctx := kernel.WithPrincipal(t.Context(), p)
		d, err := az.For(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		narrowed := Authority{Authorizer: az, Auth: &accessapitest.Authenticator{
			CurrentFunc: func(context.Context, kernel.Principal) (kernel.Principal, error) {
				return scoped(t, "system:identities:r"), nil
			},
		}}
		if err := narrowed.Recheck(accessapi.WithDecider(ctx, d), wr); !errors.Is(err, kernel.ErrForbidden) {
			t.Errorf("Recheck: %v, want ErrForbidden", err)
		}
	})

	t.Run("evaluation fails", func(t *testing.T) {
		boom := errors.New("store down")
		failing := Authority{Auth: &accessapitest.Authenticator{}, Authorizer: &accessapitest.Authorizer{
			DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) { return nil, boom },
		}}
		ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
		if err := failing.Check(ctx, rd); !errors.Is(err, boom) {
			t.Errorf("Check: %v, want the evaluation's error", err)
		}
		if err := failing.Recheck(ctx, rd); !errors.Is(err, boom) {
			t.Errorf("Recheck: %v, want the evaluation's error", err)
		}
	})
}
