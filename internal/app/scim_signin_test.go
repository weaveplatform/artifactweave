package app

import (
	"context"
	"io"
	"log/slog"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// TestUnitSCIMSignInProviderWiring checks that scim.sign_in_provider reaches
// the federated core as the provider it names: an external provider's kind
// and name, split at the first colon, and no provider at all for an unset
// value or ldap, whose gate is the authenticator's own switch. A value that
// designated the wrong provider would let it take every provisioned user's
// first sign-in.
func TestUnitSCIMSignInProviderWiring(t *testing.T) {
	for setting, want := range map[string]accessapi.ExternalProvider{
		"":                {},
		"ldap":            {},
		"saml:corp":       {Kind: accessapi.ExternalSAML, Name: "corp"},
		"oauth:git:hub":   {Kind: accessapi.ExternalOAuth, Name: "git:hub"},
		"crowd:default":   {Kind: accessapi.ExternalCrowd, Name: "default"},
		"httpsso:default": {Kind: accessapi.ExternalHTTPSSO, Name: "default"},
	} {
		if got := designatedProvider(setting); got != want {
			t.Errorf("designatedProvider(%q) = %+v, want %+v", setting, got, want)
		}
	}
	cfg := testConfig(t)
	cfg.SCIM.SignInProvider = "saml:corp"
	rt := storekit.Get[*Runtime](t)(OpenRuntime(t.Context(), cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), RuntimeOptions{}))
	t.Cleanup(func() { storekit.Must(t, rt.Close(context.Background())) })
	logins, err := externalLogins(rt.Store, cfg.Access(), httpSSOTrusted(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if want := (accessapi.ExternalProvider{Kind: accessapi.ExternalSAML, Name: "corp"}); logins.Designated != want {
		t.Fatalf("Logins.Designated = %+v, want %+v", logins.Designated, want)
	}
	cfg.SCIM.SignInProvider = "ldap"
	if logins, err = externalLogins(rt.Store, cfg.Access(), httpSSOTrusted(cfg)); err != nil || logins.Designated != (accessapi.ExternalProvider{}) {
		t.Fatalf("ldap designates an external provider: %+v, %v", logins, err)
	}
}
