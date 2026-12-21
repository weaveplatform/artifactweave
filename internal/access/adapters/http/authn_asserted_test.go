package accesshttp

import (
	"context"
	"net/http"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

type keptKey struct{}

// TestUnitAuthenticateAsserted runs Authenticate over a stub Asserted: a
// success reaches the handler with the principal, its decider and the
// credential keepers' context; an error answers 401 with the challenge; not
// asserted falls through to anonymous; explicit credentials beside an
// assertion are used and the assertion is never asked.
func TestUnitAuthenticateAsserted(t *testing.T) {
	db := inmem.New()
	cheapSeed(t, db)
	if err := db.Settings().Put(t.Context(), settings.SettingAnonymousAccess, true); err != nil {
		t.Fatal(err)
	}
	a, err := authn.NewAuthenticator(db.Users(), db.Settings(), authn.Options{Hash: testHash})
	if err != nil {
		t.Fatal(err)
	}
	var (
		asked    int
		answer   kernel.Principal
		asserted bool
		refusal  error
	)
	o := testAuthnOptions(a, db)
	o.Asserted = func(context.Context) (kernel.Principal, bool, error) {
		asked++
		return answer, asserted, refusal
	}
	o.CredentialKeepers = []func(context.Context, *http.Request, kernel.Principal) context.Context{
		func(ctx context.Context, _ *http.Request, p kernel.Principal) context.Context {
			return context.WithValue(ctx, keptKey{}, p.Name)
		},
	}
	var (
		got     kernel.Principal
		decider accessapi.Decider
		kept    any
		reached bool
	)
	h := Authenticate(o)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		reached = true
		got, _ = kernel.FromContext(r.Context())
		decider, _ = accessapi.DeciderFrom(r.Context())
		kept = r.Context().Value(keptKey{})
	}))
	const path = "/artifactory/api/repositories"
	reset := func(p kernel.Principal, ok bool, err error) {
		asked, answer, asserted, refusal = 0, p, ok, err
		got, decider, kept, reached = kernel.Principal{}, nil, nil, false
	}

	t.Run("success", func(t *testing.T) {
		reset(kernel.Principal{Name: "alice", Realm: "http-sso"}, true, nil)
		rec := do(t, h, http.MethodGet, path, nil, "")
		if !reached || got.Name != "alice" || got.Anonymous || decider == nil || kept != "alice" || asked != 1 {
			t.Fatalf("status %d: principal %+v, decider %v, kept %v, asked %d", rec.Code, got, decider, kept, asked)
		}
	})
	t.Run("error", func(t *testing.T) {
		reset(kernel.Principal{}, true, kernel.ErrBadCredentials)
		rec := do(t, h, http.MethodGet, path, nil, "")
		if reached || rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") == "" {
			t.Fatalf("a refused assertion: %d, challenge %q, reached %v", rec.Code, rec.Header().Get("WWW-Authenticate"), reached)
		}
	})
	t.Run("registry_principal", func(t *testing.T) {
		reset(kernel.Principal{Name: "alice", Registry: &kernel.RegistryAccess{}}, true, nil)
		if rec := do(t, h, http.MethodGet, path, nil, ""); reached || rec.Code != http.StatusUnauthorized {
			t.Fatalf("a registry-only principal off the registry: %d", rec.Code)
		}
	})
	t.Run("not_asserted", func(t *testing.T) {
		reset(kernel.Principal{}, false, nil)
		do(t, h, http.MethodGet, path, nil, "")
		if !reached || !got.Anonymous || asked != 1 {
			t.Fatalf("not asserted: %+v, asked %d", got, asked)
		}
	})
	t.Run("credentials_win", func(t *testing.T) {
		reset(kernel.Principal{Name: "alice"}, true, nil)
		do(t, h, http.MethodGet, path, basic("admin", "pw"), "")
		if !reached || got.Name != "admin" || asked != 0 {
			t.Fatalf("credentials beside an assertion: %+v, asked %d", got, asked)
		}
		reset(kernel.Principal{Name: "alice"}, true, nil)
		rec := do(t, h, http.MethodGet, path, basic("admin", "wrong"), "")
		if reached || rec.Code != http.StatusUnauthorized || asked != 0 {
			t.Fatalf("a wrong password beside an assertion: %d, asked %d", rec.Code, asked)
		}
	})
}
