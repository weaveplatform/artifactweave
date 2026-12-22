package app

import (
	"context"
	"io"
	"log/slog"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// TestUnitCrowdSignInWiring checks that the runtime hands serve the Crowd
// cookie sign-in: its callback adapter always, so serve mounts it once at
// start-up, and its provider on the approval page only while Crowd is
// enabled with direct_authentication off, read per request.
func TestUnitCrowdSignInWiring(t *testing.T) {
	if got := (signIn{}).adapters(); len(got) != 0 {
		t.Fatalf("adapters without a Crowd sign-in: %d", len(got))
	}
	if got := (signIn{}).providers()(t.Context()); len(got) != 0 {
		t.Fatalf("providers without a Crowd sign-in: %d", len(got))
	}
	cfg := testConfig(t)
	cfg.NativeLogin.Enabled = true
	cfg.NativeLogin.Origin = "https://login.example"
	rt := storekit.Get[*Runtime](t)(OpenRuntime(t.Context(), cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), RuntimeOptions{}))
	t.Cleanup(func() { storekit.Must(t, rt.Close(context.Background())) })
	if rt.crowd == nil || len((signIn{crowd: rt.crowd}).adapters()) != 1 {
		t.Fatal("the runtime has no Crowd callback adapter")
	}
	providers := signIn{crowd: rt.crowd}.providers()
	if got := providers(t.Context()); len(got) != 0 {
		t.Fatal("a Crowd provider before Crowd is enabled")
	}
	on, off, url, app, pw := true, false, "https://127.0.0.1:1/crowd", "artifactweave", "fixture-only"
	write := func(direct bool) {
		t.Helper()
		storekit.Must(t, rt.Store.Tx(t.Context(), func(ctx context.Context) error {
			_, err := rt.crowd.Settings.Put(ctx, accessapi.CrowdChange{
				EnableIntegration: &on, ServerURL: &url, ApplicationName: &app, Password: &pw, DirectAuthentication: &direct,
			})
			return err
		}))
	}
	write(off)
	got := providers(t.Context())
	if len(got) != 1 || got[0].Label() != "Crowd" || got[0].Ref().Kind != accessapi.ExternalCrowd {
		t.Fatalf("providers with Crowd enabled: %+v", got)
	}
	write(on)
	if got := providers(t.Context()); len(got) != 0 {
		t.Fatal("a Crowd provider under direct_authentication")
	}
}
