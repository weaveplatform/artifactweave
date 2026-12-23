package caller_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/caller"
)

// TestUnitCallerCurrentRefreshesInOrder pins the sequence a refused caller
// observes: contracts, the project guard, the credential, then the policy.
func TestUnitCallerCurrentRefreshesInOrder(t *testing.T) {
	boom := errors.New("authority unavailable")
	for _, tc := range []struct {
		name  string
		want  error
		steps []string
	}{
		{name: "current", steps: []string{"guard", "credential", "policy"}},
		{name: "missing projects", want: kernel.ErrStore},
		{name: "missing authenticator", want: kernel.ErrStore},
		{name: "missing authorizer", want: kernel.ErrStore},
		{name: "guard failure", want: boom, steps: []string{"guard"}},
		{name: "ended credential", want: kernel.ErrBadCredentials, steps: []string{"guard", "credential"}},
		{name: "credential failure", want: boom, steps: []string{"guard", "credential"}},
		{name: "policy failure", want: boom, steps: []string{"guard", "credential", "policy"}},
		{name: "missing policy", want: kernel.ErrForbidden, steps: []string{"guard", "credential", "policy"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var steps []string
			s := caller.Service{
				Projects: &accessapitest.Projects{GuardFunc: func(context.Context) error {
					steps = append(steps, "guard")
					if tc.name == "guard failure" {
						return boom
					}
					return nil
				}},
				Authenticator: &accessapitest.Authenticator{CurrentFunc: func(context.Context, kernel.Principal) (kernel.Principal, error) {
					steps = append(steps, "credential")
					switch tc.name {
					case "ended credential":
						return kernel.Principal{}, kernel.ErrNotFound
					case "credential failure":
						return kernel.Principal{}, boom
					}
					return kernel.Principal{Name: "current", Password: true}, nil
				}},
				Authorizer: &accessapitest.Authorizer{DecideFunc: func(_ context.Context, subject accessapi.Subject, _ bool) (accessapi.Decider, error) {
					steps = append(steps, "policy")
					if subject.Name != "current" || subject.Admin {
						t.Fatal("stale administrator principal reached policy")
					}
					switch tc.name {
					case "policy failure":
						return nil, boom
					case "missing policy":
						return nil, nil
					}
					return &accessapitest.Decider{Admin: true}, nil
				}},
			}
			switch tc.name {
			case "missing projects":
				s.Projects = nil
			case "missing authenticator":
				s.Authenticator = nil
			case "missing authorizer":
				s.Authorizer = nil
			}
			got, err := s.Current(t.Context(), kernel.Principal{Name: "stale", Admin: true})
			if !errors.Is(err, tc.want) || !reflect.DeepEqual(steps, tc.steps) {
				t.Fatalf("error=%v want=%v steps=%v want=%v", err, tc.want, steps, tc.steps)
			}
			if tc.want != nil {
				return
			}
			storekit.Same(t, "refreshed name", "current", got.Name())
			storekit.Same(t, "refreshed credential", kernel.CredentialReference{Name: "current", Password: true}, got.Credential())
			storekit.Same(t, "platform administrator", true, got.IsAdmin())
			bound := got.WithCaller(t.Context())
			p, ok := kernel.FromContext(bound)
			storekit.Same(t, "bound principal", [2]any{"current", true}, [2]any{p.Name, ok})
			if _, ok := accessapi.DeciderFrom(bound); !ok {
				t.Fatal("the refreshed decider was not bound with its principal")
			}
		})
	}
}

// callerWorld answers for "owner", who administers project "team" and may
// read libs/artifact, until revoked.
type callerWorld struct {
	db        *inmem.Store
	revoked   bool
	refreshes []kernel.CredentialReference
}

func (w *callerWorld) service(t *testing.T) caller.Service {
	return caller.Service{
		Store: w.db,
		Projects: &accessapitest.Projects{GuardFunc: func(ctx context.Context) error {
			if !w.db.InTx(ctx) {
				t.Fatal("authority refresh escaped the transaction")
			}
			return nil
		}},
		Authenticator: &accessapitest.Authenticator{CurrentFunc: func(_ context.Context, stale kernel.Principal) (kernel.Principal, error) {
			w.refreshes = append(w.refreshes, stale.CredentialReference())
			storekit.Same(t, "no inherited administrator grant", false, stale.Admin)
			if w.revoked {
				return kernel.Principal{}, kernel.ErrNotFound
			}
			stale.TokenExpires = storekit.At(60)
			return stale, nil
		}},
		Authorizer: &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
			return &accessapitest.Decider{
				HasProjectAdministrationFunc: func() bool { return true },
				ManagesProjectFunc: func(key string, op accessapi.ProjectOperation) bool {
					return key == "team" && op == accessapi.ProjectManage
				},
				AllowsFunc: func(_ accessapi.ResourceType, r accessapi.Repo, p string, want accessapi.Actions) bool {
					return r.Key == "libs" && p == "artifact" && want == accessapi.ActionRead
				},
			}, nil
		}},
	}
}

func TestUnitCallerSignedInAuthority(t *testing.T) {
	w := &callerWorld{db: inmem.New()}
	s := w.service(t)
	for name, authorize := range map[string]func(context.Context) (caller.Policy, error){
		"archive": s.Archive, "cleanup": s.Cleanup,
		"archive run": func(ctx context.Context) (caller.Policy, error) { return s.ArchiveRun(ctx, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			_, err := authorize(t.Context())
			storekit.WantErr(t, err, kernel.ErrUnauthenticated)
			owner := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "owner", Password: true})
			storekit.Must(t, w.db.Tx(owner, func(ctx context.Context) error {
				authority := storekit.Get[caller.Policy](t)(authorize(ctx))
				storekit.Same(t, "administers some project", true, authority.Any())
				storekit.Same(t, "its own project only", [2]bool{true, false}, [2]bool{authority.Allows("team"), authority.Allows("other")})
				storekit.Same(t, "not a platform administrator", false, authority.IsAdmin())
				return nil
			}))
			w.revoked = true
			defer func() { w.revoked = false }()
			err = w.db.Tx(owner, func(ctx context.Context) error {
				_, err := authorize(ctx)
				return err
			})
			storekit.WantErr(t, err, kernel.ErrBadCredentials)
		})
	}
}

func TestUnitCallerArchiveRunRefreshesSavedCredential(t *testing.T) {
	w := &callerWorld{db: inmem.New()}
	s := w.service(t)
	ctx := t.Context()
	for _, invalid := range []kernel.CredentialReference{
		{},
		{Name: "owner"},
		{Name: "owner", Anonymous: true, Password: true},
		{Name: "owner", TokenID: "registry-token", Registry: &kernel.RegistryReference{}},
	} {
		_, err := s.ArchiveRun(ctx, &invalid)
		storekit.WantErr(t, err, kernel.ErrBadCredentials)
	}
	storekit.Same(t, "invalid credentials rejected before refresh", 0, len(w.refreshes))

	ref := kernel.CredentialReference{Name: "owner", TokenID: "saved-token"}
	// The signed-in administrator must not replace the saved identity.
	ctx = kernel.WithPrincipal(ctx, kernel.Principal{Name: "another-admin", Admin: true})
	storekit.Must(t, w.db.Tx(ctx, func(ctx context.Context) error {
		authority := storekit.Get[caller.Policy](t)(s.ArchiveRun(ctx, &ref))
		repo := artifactsapi.ProjectRepository{Key: "libs"}
		storekit.Same(t, "current token expiry", true, storekit.At(60).Equal(authority.TokenExpiration()))
		storekit.Same(t, "current read permission", true, authority.CanRead(repo, "artifact"))
		storekit.Same(t, "saved credential gained no delete permission", false, authority.CanDelete(repo, "artifact"))
		return nil
	}))
	storekit.Same(t, "refresh uses the saved identity", []kernel.CredentialReference{ref}, w.refreshes)
}

func TestUnitCallerRestoreCleanupBindsTheOriginalContext(t *testing.T) {
	w := &callerWorld{db: inmem.New()}
	s := w.service(t)
	_, err := s.RestoreCleanup(t.Context(), kernel.CredentialReference{Name: "owner"})
	storekit.WantErr(t, err, kernel.ErrBadCredentials)
	storekit.Same(t, "an unverifiable reference is refused before refresh", 0, len(w.refreshes))

	ref := kernel.CredentialReference{Name: "owner", Password: true}
	// RestoreCleanup opens its own transaction: the guard above fails the
	// test if the refresh runs outside one.
	restored := storekit.Get[context.Context](t)(s.RestoreCleanup(t.Context(), ref))
	storekit.Same(t, "the closed transaction is not retained", false, w.db.InTx(restored))
	p, ok := kernel.FromContext(restored)
	storekit.Same(t, "restored principal", [2]any{"owner", true}, [2]any{p.Name, ok})
	if _, ok := accessapi.DeciderFrom(restored); !ok {
		t.Fatal("the restored caller carries no decider")
	}

	w.revoked = true
	_, err = s.RestoreCleanup(t.Context(), ref)
	storekit.WantErr(t, err, kernel.ErrBadCredentials)
}
