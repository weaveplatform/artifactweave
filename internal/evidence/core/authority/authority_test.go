package authority_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/authority"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

const (
	subjectPath  = "org/app/1.0/app-1.0.jar"
	documentPath = ".evidence/aa11/sbom.json"
)

var libs = accessapi.Repo{Key: "libs-local", Class: "local"}

// holding is a decider that holds held on subjectPath of libs in section
// rt, and nothing anywhere else.
func holding(rt accessapi.ResourceType, held accessapi.Actions) *accessapitest.Decider {
	return &accessapitest.Decider{
		AllowsFunc: func(asked accessapi.ResourceType, repo accessapi.Repo, path string, want accessapi.Actions) bool {
			return asked == rt && repo == libs && path == subjectPath && want&^held == 0
		},
	}
}

func as(d accessapi.Decider) context.Context {
	return accessapi.WithCaller(context.Background(), kernel.Principal{Name: "alice"}, d)
}

// TestUnitEvidenceAuthority: each operation needs every one of its
// permissions, on the subject's path and in the subject's section, and a
// write is judged by the caller's authority as it is inside the
// transaction, not as the request was admitted.
func TestUnitEvidenceAuthority(t *testing.T) {
	needs := map[authority.Operation][]accessapi.Actions{
		authority.Create: {accessapi.ActionRead, accessapi.ActionAnnotate},
		authority.Read:   {accessapi.ActionRead},
		authority.Revoke: {accessapi.ActionRead, accessapi.ActionDelete},
	}
	everything := accessapi.ActionRead | accessapi.ActionAnnotate | accessapi.ActionWrite |
		accessapi.ActionDelete | accessapi.ActionManage | accessapi.ActionScan | accessapi.ActionExecute

	// current answers AllowCurrent's questions with d, whatever the
	// request's decider says.
	current := func(d accessapi.Decider) authority.Authority {
		return authority.Authority{
			Authenticator: &accessapitest.Authenticator{},
			Authorizer: &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
				return d, nil
			}},
			Projects: &accessapitest.Projects{},
		}
	}
	// Both checks, each given d as the authority it reads: Allow from the
	// request, AllowCurrent from the evaluation in the transaction, with a
	// request decider that would answer the opposite.
	checks := map[string]func(d accessapi.Decider, rt accessapi.ResourceType, path string, op authority.Operation) error{
		"Allow": func(d accessapi.Decider, rt accessapi.ResourceType, path string, op authority.Operation) error {
			return authority.Authority{}.Allow(as(d), rt, libs, path, op)
		},
		"AllowCurrent": func(d accessapi.Decider, rt accessapi.ResourceType, path string, op authority.Operation) error {
			stale := &accessapitest.Decider{Admin: !errors.Is(authority.Authority{}.Allow(as(d), rt, libs, path, op), nil)}
			return current(d).AllowCurrent(as(stale), rt, libs, path, op)
		},
	}

	for name, check := range checks {
		for _, rt := range []accessapi.ResourceType{accessapi.ResourceArtifact, accessapi.ResourceBuild} {
			other := accessapi.ResourceBuild
			if rt == other {
				other = accessapi.ResourceArtifact
			}
			for op, actions := range needs {
				var all accessapi.Actions
				for _, a := range actions {
					all |= a
				}
				if err := check(holding(rt, all), rt, subjectPath, op); err != nil {
					t.Errorf("%s: operation %d with its permissions in %s = %v", name, op, rt, err)
				}
				for _, missing := range actions {
					if err := check(holding(rt, everything&^missing), rt, subjectPath, op); !errors.Is(err, kernel.ErrForbidden) {
						t.Errorf("%s: operation %d without action %d in %s = %v, want forbidden", name, op, missing, rt, err)
					}
				}
				// The permissions on the subject say nothing about the
				// document's path, and those of one section nothing about
				// the other.
				if err := check(holding(rt, everything), rt, documentPath, op); !errors.Is(err, kernel.ErrForbidden) {
					t.Errorf("%s: operation %d judged on the document path in %s = %v, want forbidden", name, op, rt, err)
				}
				if err := check(holding(other, everything), rt, subjectPath, op); !errors.Is(err, kernel.ErrForbidden) {
					t.Errorf("%s: operation %d in %s with the permissions of %s = %v, want forbidden", name, op, rt, other, err)
				}
			}
			// No operation, and one that does not exist, ask for no action.
			for _, op := range []authority.Operation{0, authority.Revoke + 1} {
				if err := check(holding(rt, everything), rt, subjectPath, op); !errors.Is(err, kernel.ErrForbidden) {
					t.Errorf("%s: operation %d = %v, want forbidden", name, op, err)
				}
			}
		}
	}

	for subject, want := range map[evidenceapi.SubjectType]accessapi.ResourceType{
		evidenceapi.SubjectArtifact:      accessapi.ResourceArtifact,
		evidenceapi.SubjectPackage:       accessapi.ResourceArtifact,
		evidenceapi.SubjectEntity:        accessapi.ResourceArtifact,
		evidenceapi.SubjectBuild:         accessapi.ResourceBuild,
		evidenceapi.SubjectReleaseBundle: accessapi.ResourceReleaseBundle,
		"":                               accessapi.ResourceArtifact,
	} {
		if got := authority.Resource(subject); got != want {
			t.Errorf("Resource(%q) = %q, want %q", subject, got, want)
		}
	}

	// Without a decider, and with a principal no decider was bound to,
	// Allow refuses.
	admin := &accessapitest.Decider{Admin: true}
	for name, ctx := range map[string]context.Context{
		"no caller":           context.Background(),
		"an unbound decider":  kernel.WithPrincipal(as(admin), kernel.Principal{Name: "bob"}),
		"a principal without": kernel.WithPrincipal(context.Background(), kernel.Principal{Name: "bob"}),
	} {
		err := authority.Authority{}.Allow(ctx, accessapi.ResourceArtifact, libs, subjectPath, authority.Read)
		if !errors.Is(err, kernel.ErrForbidden) {
			t.Errorf("Allow with %s = %v, want forbidden", name, err)
		}
	}
}

// TestUnitEvidenceAuthorityCurrentOrder: AllowCurrent takes the guard,
// rechecks the credential and evaluates the permissions, in that order and
// for the refreshed principal, and names what each failure was.
func TestUnitEvidenceAuthorityCurrentOrder(t *testing.T) {
	errBroken := errors.New("broken")
	type world struct {
		guardErr, currentErr, decideErr error
		registry, noDecider             bool
	}
	run := func(w world) ([]string, error) {
		var calls []string
		a := authority.Authority{
			Authenticator: &accessapitest.Authenticator{
				CurrentFunc: func(_ context.Context, p kernel.Principal) (kernel.Principal, error) {
					calls = append(calls, "current")
					p.Name = "alice-now"
					return p, w.currentErr
				},
				CurrentRegistryFunc: func(_ context.Context, p kernel.Principal) (kernel.Principal, error) {
					calls = append(calls, "current registry")
					p.Name = "alice-now"
					return p, w.currentErr
				},
			},
			Authorizer: &accessapitest.Authorizer{DecideFunc: func(_ context.Context, s accessapi.Subject, _ bool) (accessapi.Decider, error) {
				calls = append(calls, "decide "+s.Name)
				if w.noDecider {
					return nil, w.decideErr
				}
				return &accessapitest.Decider{Admin: true}, w.decideErr
			}},
			Projects: &accessapitest.Projects{GuardFunc: func(context.Context) error {
				calls = append(calls, "guard")
				return w.guardErr
			}},
		}
		p := kernel.Principal{Name: "alice"}
		if w.registry {
			p.Registry = &kernel.RegistryAccess{}
		}
		ctx := kernel.WithPrincipal(context.Background(), p)
		return calls, a.AllowCurrent(ctx, accessapi.ResourceArtifact, libs, subjectPath, authority.Create)
	}

	for _, c := range []struct {
		name  string
		w     world
		calls []string
		want  error
	}{
		{"allowed", world{}, []string{"guard", "current", "decide alice-now"}, nil},
		{"a registry token", world{registry: true}, []string{"guard", "current registry", "decide alice-now"}, nil},
		{"the guard fails", world{guardErr: errBroken}, []string{"guard"}, errBroken},
		{"the user or token is gone", world{currentErr: kernel.ErrNotFound}, []string{"guard", "current"}, kernel.ErrBadCredentials},
		{"the credential is refused", world{currentErr: kernel.ErrBadCredentials}, []string{"guard", "current"}, kernel.ErrBadCredentials},
		{"the credential cannot be read", world{currentErr: errBroken}, []string{"guard", "current"}, errBroken},
		{"the permissions cannot be read", world{decideErr: errBroken}, []string{"guard", "current", "decide alice-now"}, errBroken},
		{"no decider", world{noDecider: true}, []string{"guard", "current", "decide alice-now"}, kernel.ErrForbidden},
	} {
		calls, err := run(c.w)
		if !errors.Is(err, c.want) || !slices.Equal(calls, c.calls) {
			t.Errorf("%s: %v after %v; want %v after %v", c.name, err, calls, c.want, c.calls)
		}
	}
	// A gone credential is told apart from a missing subject.
	if _, err := run(world{currentErr: kernel.ErrNotFound}); errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a gone credential reads as not found: %v", err)
	}

	ctx := kernel.WithPrincipal(context.Background(), kernel.Principal{Name: "alice"})
	ask := func(ctx context.Context, a authority.Authority) error {
		return a.AllowCurrent(ctx, accessapi.ResourceArtifact, libs, subjectPath, authority.Read)
	}
	whole := authority.Authority{Authenticator: &accessapitest.Authenticator{}, Authorizer: &accessapitest.Authorizer{
		DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
			return &accessapitest.Decider{Admin: true}, nil
		},
	}}
	if err := ask(ctx, whole); err != nil {
		t.Errorf("without projects there is no guard to take: %v", err)
	}
	if err := ask(context.Background(), whole); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Errorf("without a caller = %v, want unauthenticated", err)
	}
	for name, a := range map[string]authority.Authority{
		"no authenticator": {Authorizer: whole.Authorizer},
		"no authorizer":    {Authenticator: whole.Authenticator},
	} {
		if err := ask(ctx, a); !errors.Is(err, apierror.ErrNotImplemented) {
			t.Errorf("%s = %v, want not implemented", name, err)
		}
	}
}
