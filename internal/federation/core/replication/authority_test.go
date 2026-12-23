package replication_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/federation/core/replication"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

func TestUnitReplicationRefreshesAuthorityBeforeGlobalAccess(t *testing.T) {
	boom := errors.New("authority unavailable")
	for _, tc := range []struct {
		name  string
		want  error
		steps []string
	}{
		{"current", nil, []string{"guard", "credential", "policy"}},
		{"anonymous", kernel.ErrUnauthenticated, nil},
		{"missing projects", kernel.ErrStore, nil},
		{"missing authenticator", kernel.ErrStore, nil},
		{"missing authorizer", kernel.ErrStore, nil},
		{"guard failure", boom, []string{"guard"}},
		{"ended credential", kernel.ErrBadCredentials, []string{"guard", "credential"}},
		{"credential failure", boom, []string{"guard", "credential"}},
		{"policy failure", boom, []string{"guard", "credential", "policy"}},
		{"missing policy", kernel.ErrForbidden, []string{"guard", "credential", "policy"}},
		{"denied policy", kernel.ErrForbidden, []string{"guard", "credential", "policy"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := inmem.New()
			var steps []string
			access := accessapi.API{
				Projects: &accessapitest.Projects{GuardFunc: func(ctx context.Context) error {
					if !st.InTx(ctx) {
						t.Fatal("guard outside replication transaction")
					}
					steps = append(steps, "guard")
					if tc.name == "guard failure" {
						return boom
					}
					return nil
				}},
				Authenticator: &accessapitest.Authenticator{CurrentFunc: func(context.Context, kernel.Principal) (kernel.Principal, error) {
					steps = append(steps, "credential")
					if tc.name == "ended credential" {
						return kernel.Principal{}, kernel.ErrNotFound
					}
					if tc.name == "credential failure" {
						return kernel.Principal{}, boom
					}
					return kernel.Principal{Name: "current"}, nil
				}},
				Authorizer: &accessapitest.Authorizer{DecideFunc: func(_ context.Context, subject accessapi.Subject, _ bool) (accessapi.Decider, error) {
					steps = append(steps, "policy")
					if subject.Name != "current" || subject.Admin {
						t.Fatal("stale identity supplied to policy")
					}
					if tc.name == "policy failure" {
						return nil, boom
					}
					if tc.name == "missing policy" {
						return nil, nil
					}
					return &accessapitest.Decider{Admin: tc.name != "denied policy"}, nil
				}},
			}
			switch tc.name {
			case "missing projects":
				access.Projects = nil
			case "missing authenticator":
				access.Authenticator = nil
			case "missing authorizer":
				access.Authorizer = nil
			}
			service := replication.Service{
				Store: st, Settings: st.Settings(), Schedules: st.Schedules(),
				Authorize: replication.Authority{Store: st, Access: access}.CurrentPolicy,
			}
			p := kernel.Principal{Name: "stale", Admin: true}
			if tc.name == "anonymous" {
				p = kernel.Anonymous
			}
			ctx := accessapi.WithCaller(t.Context(), p, &accessapitest.Decider{Admin: true})
			_, err := service.Global(ctx)
			if !errors.Is(err, tc.want) || !reflect.DeepEqual(steps, tc.steps) {
				t.Fatalf("err=%v want=%v steps=%v want=%v", err, tc.want, steps, tc.steps)
			}
		})
	}
}

func TestUnitRestoreTransferCallerRestoresOnlyCurrentOriginalCredentialOutsideTransaction(t *testing.T) {
	boom := errors.New("current authority unavailable")
	for _, test := range []struct {
		name string
		want error
	}{
		{"current", nil},
		{"registry", nil},
		{"guard", boom},
		{"missing", kernel.ErrBadCredentials},
		{"credential", boom},
		{"anonymous", kernel.ErrBadCredentials},
		{"permissions", boom},
		{"nil decider", kernel.ErrForbidden},
		{"typed nil decider", kernel.ErrForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := inmem.New()
			reference := kernel.CredentialReference{Name: "original", Password: true, PasswordRevision: [32]byte{8}}
			if test.name == "registry" {
				reference = kernel.CredentialReference{Name: "original", TokenID: "original-token", Registry: &kernel.RegistryReference{
					Verified: true,
					Scope:    "artifact:source:r",
					Access:   kernel.RegistryAccess{Realm: "source", Grants: []kernel.RegistryGrant{{Type: "repository", Name: "selected", Actions: []string{"pull"}}}},
				}}
			}
			steps := []string{}
			checkTx := func(ctx context.Context) {
				t.Helper()
				if !store.InTx(ctx) {
					t.Fatal("authority refresh outside guarded transaction")
				}
			}
			access := accessapi.API{}
			access.Projects = &accessapitest.Projects{GuardFunc: func(ctx context.Context) error {
				checkTx(ctx)
				steps = append(steps, "guard")
				if test.name == "guard" {
					return boom
				}
				return nil
			}}
			refresh := func(ctx context.Context, principal kernel.Principal) (kernel.Principal, error) {
				checkTx(ctx)
				steps = append(steps, "credential")
				if principal.Admin || len(principal.Groups) != 0 || principal.Name != "original" {
					t.Fatal("reference restored cached authority or lost original credential")
				}
				if !reflect.DeepEqual(principal.CredentialReference(), reference) {
					t.Fatal("restoration lost retained credential binding")
				}
				if test.name == "missing" {
					return kernel.Principal{}, kernel.ErrNotFound
				}
				if test.name == "credential" {
					return kernel.Principal{}, boom
				}
				if test.name == "anonymous" {
					return kernel.Anonymous, nil
				}
				principal.Groups = []string{"current-group"}
				return principal, nil
			}
			access.Authenticator = &accessapitest.Authenticator{
				CurrentFunc: func(ctx context.Context, p kernel.Principal) (kernel.Principal, error) {
					if test.name == "registry" {
						t.Fatal("registry credential treated as HTTP")
					}
					return refresh(ctx, p)
				},
				CurrentRegistryFunc: func(ctx context.Context, p kernel.Principal) (kernel.Principal, error) {
					if p.Registry == nil || p.Password || p.TokenID != "original-token" || p.Scope.String() != "artifact:source:r" {
						t.Fatal("retained registry narrowing lost")
					}
					return refresh(ctx, p)
				},
			}
			access.Authorizer = &accessapitest.Authorizer{DecideFunc: func(ctx context.Context, subject accessapi.Subject, _ bool) (accessapi.Decider, error) {
				checkTx(ctx)
				steps = append(steps, "permissions")
				if subject.Admin || !reflect.DeepEqual(subject.Groups, []string{"current-group"}) {
					t.Fatal("policy received stale authority")
				}
				if test.name == "permissions" {
					return nil, boom
				}
				if test.name == "nil decider" {
					return nil, nil
				}
				if test.name == "typed nil decider" {
					return (*accessapitest.Decider)(nil), nil
				}
				return &accessapitest.Decider{}, nil
			}}
			authority := replication.Authority{Store: store, Access: access}
			original := reference.Principal()
			original.Admin, original.Groups = true, []string{"stale-group"}
			ctx, err := authority.RestoreTransferCaller(t.Context(), original.CredentialReference())
			if !errors.Is(err, test.want) {
				t.Fatal("restore classification", err, test.want)
			}
			if err != nil {
				if ctx != nil {
					t.Fatal("failed restore returned caller")
				}
				return
			}
			if store.InTx(ctx) {
				t.Fatal("restoration leaked transaction")
			}
			current, ok := kernel.FromContext(ctx)
			if !ok || current.Name != "original" || current.Admin || !reflect.DeepEqual(current.Groups, []string{"current-group"}) {
				t.Fatal("restored caller did not preserve verified identity")
			}
			if _, ok := accessapi.DeciderFrom(ctx); !ok {
				t.Fatal("current permission decision not bound")
			}
			if !reflect.DeepEqual(steps, []string{"guard", "credential", "permissions"}) {
				t.Fatal("authority refresh order", steps)
			}
			if err := store.Tx(t.Context(), func(ctx context.Context) error {
				_, err := authority.RestoreTransferCaller(ctx, original.CredentialReference())
				return err
			}); !errors.Is(err, kernel.ErrInvalid) {
				t.Fatal("transactional restoration admitted", err)
			}
		})
	}
}
