package webhook_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/notifications/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/port"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/webhook"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

func TestUnitWebhookAuthorityRefreshesBeforeSubscriptionAccess(t *testing.T) {
	boom := errors.New("authority unavailable")
	for _, tc := range []struct {
		name  string
		want  error
		steps []string
	}{
		{name: "current", steps: []string{"guard", "credential", "policy"}},
		{name: "anonymous", want: kernel.ErrUnauthenticated},
		{name: "missing projects", want: webhook.ErrAuthorityUnavailable},
		{name: "missing authenticator", want: webhook.ErrAuthorityUnavailable},
		{name: "missing authorizer", want: webhook.ErrAuthorityUnavailable},
		{name: "guard failure", want: boom, steps: []string{"guard"}},
		{name: "ended credential", want: kernel.ErrBadCredentials, steps: []string{"guard", "credential"}},
		{name: "credential failure", want: boom, steps: []string{"guard", "credential"}},
		{name: "policy failure", want: boom, steps: []string{"guard", "credential", "policy"}},
		{name: "missing policy", want: kernel.ErrForbidden, steps: []string{"guard", "credential", "policy"}},
		{name: "denied policy", want: kernel.ErrForbidden, steps: []string{"guard", "credential", "policy"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			txs := memtx.New()
			st := inmem.New(txs)
			var steps []string
			access := accessapi.API{
				Projects: &accessapitest.Projects{GuardFunc: func(ctx context.Context) error {
					if !txs.InTx(ctx) {
						t.Fatal("authority guard does not join subscription transaction")
					}
					steps = append(steps, "guard")
					if tc.name == "guard failure" {
						return boom
					}
					return nil
				}},
				Authenticator: &accessapitest.Authenticator{CurrentFunc: func(_ context.Context, _ kernel.Principal) (kernel.Principal, error) {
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
						t.Fatal("policy used the request's stale identity")
					}
					if tc.name == "policy failure" {
						return nil, boom
					}
					if tc.name == "missing policy" {
						return nil, nil
					}
					return &accessapitest.Decider{HasWebhookAccessFunc: func(url string, action kernel.ScopeActions) bool {
						if url != "https://configured.example" || action != kernel.ScopeRead {
							t.Fatal("policy used another platform URL or action")
						}
						return tc.name != "denied policy"
					}}, nil
				}},
			}
			authority := webhook.Authority{
				Projects: access.Projects, Authenticator: access.Authenticator, Authorizer: access.Authorizer,
				ServiceURL: "https://configured.example",
			}
			// A contract the composition did not wire must reach the
			// authority as a nil interface, not a typed nil pointer.
			switch tc.name {
			case "missing projects":
				authority.Projects = nil
			case "missing authenticator":
				authority.Authenticator = nil
			case "missing authorizer":
				authority.Authorizer = nil
			}
			a := webhook.Administration{Service: webhook.Service{Store: st}, Authorize: authority.Current}
			p := kernel.Principal{Name: "stale", Admin: true}
			if tc.name == "anonymous" {
				p = kernel.Anonymous
			}
			ctx := accessapi.WithCaller(t.Context(), p, &accessapitest.Decider{Admin: true})
			got, err := a.List(ctx, port.WebhookFilter{})
			if !errors.Is(err, tc.want) || !reflect.DeepEqual(steps, tc.steps) {
				t.Fatalf("err=%v want=%v steps=%v want=%v", err, tc.want, steps, tc.steps)
			}
			if err == nil && got == nil || err != nil && got != nil {
				t.Fatal("list published an invalid or partial result")
			}
		})
	}
}

// The missing-contracts refusal leaves Current as the sentinel itself: the
// module root's binding recognises exactly this value to answer a client.
func TestUnitWebhookAuthorityUnavailableIsUnwrapped(t *testing.T) {
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "manager"})
	policy, err := webhook.Authority{}.Current(ctx, kernel.ScopeRead)
	if policy != nil || err != webhook.ErrAuthorityUnavailable { //nolint:errorlint // identity is the contract
		t.Fatalf("Current = %v, %v; want the bare sentinel", policy, err)
	}
}

// A caller's project and domain reach the decider with the configured
// platform URL and the action the operation asked for.
func TestUnitWebhookAuthorityPolicyAsksPerProjectAndDomain(t *testing.T) {
	var asked []string
	decider := &accessapitest.Decider{ManagesWebhookFunc: func(projectKey, domain, serviceURL string, want kernel.ScopeActions) bool {
		asked = append(asked, projectKey+"|"+domain+"|"+serviceURL)
		return want == kernel.ScopeExecute
	}, HasWebhookAccessFunc: func(_ string, want kernel.ScopeActions) bool { return want == kernel.ScopeExecute }}
	authority := webhook.Authority{
		Projects: &accessapitest.Projects{},
		Authenticator: &accessapitest.Authenticator{CurrentFunc: func(_ context.Context, p kernel.Principal) (kernel.Principal, error) {
			return p, nil
		}},
		Authorizer: &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
			return decider, nil
		}},
		ServiceURL: "https://configured.example",
	}
	ctx := accessapi.WithCaller(t.Context(), kernel.Principal{Name: "manager"}, decider)
	for action, want := range map[kernel.ScopeActions]bool{kernel.ScopeExecute: true, kernel.ScopeWrite: false} {
		asked = nil
		policy, err := authority.Current(ctx, action)
		if err != nil {
			t.Fatal(err)
		}
		if policy.Any() != want || policy.Allows("team", "user") != want {
			t.Errorf("action %v: policy did not carry the action to the decider", action)
		}
		if !reflect.DeepEqual(asked, []string{"team|user|https://configured.example"}) {
			t.Errorf("action %v: decider was asked %v", action, asked)
		}
	}
}
