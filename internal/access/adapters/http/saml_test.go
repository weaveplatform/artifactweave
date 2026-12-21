package accesshttp

import (
	"context"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/access/core/authz"
	"github.com/weaveplatform/artifactweave/internal/access/core/project"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	accessgen "github.com/weaveplatform/artifactweave/internal/platform/gen/access"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// TestUnitSAMLHandlersRecheckAdminInTransaction proves every SAML handler
// asks the authorizer again inside its transaction: a caller the middleware
// let through as an administrator, but who no longer is one by the time the
// transaction holds the administration guard, is refused 403 and writes
// nothing.
func TestUnitSAMLHandlersRecheckAdminInTransaction(t *testing.T) {
	s, db := projectAccessWorld(t)
	// The principal the middleware authenticated is an administrator; what
	// the credential resolves to inside the transaction is not.
	s.deps.API.Authenticator = &accessapitest.Authenticator{
		CurrentFunc: func(_ context.Context, p kernel.Principal) (kernel.Principal, error) {
			p.Admin = false
			return p, nil
		},
	}
	s.deps.API.Authorizer = &accessapitest.Authorizer{
		DecideFunc: func(ctx context.Context, subject accessapi.Subject, _ bool) (accessapi.Decider, error) {
			return authz.New(ctx, authz.Sources{
				Permissions: db.Permissions(), Groups: db.Groups(), Projects: db.Projects(),
				Roles: project.Service{Store: db}, Repositories: support.ProjectRepositories(db),
			}, subject)
		},
	}
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "alice", Admin: true})
	name := "Default"
	body := accessgen.SamlSetting{
		Name: &name, LoginUrl: ptr("https://idp.example/sso"), LogoutUrl: ptr("https://idp.example/slo"),
		Certificate: ptr("x"), ServiceProviderName: ptr("sp"),
	}
	create := accessgen.CreateSamlSettingJSONRequestBody{
		Name: name, LoginUrl: *body.LoginUrl, LogoutUrl: *body.LogoutUrl, Certificate: *body.Certificate,
		ServiceProviderName: *body.ServiceProviderName,
	}
	calls := map[string]func() error{
		"list": func() error {
			_, err := s.GetAllSamlSettings(ctx, accessgen.GetAllSamlSettingsRequestObject{})
			return err
		},
		"create": func() error {
			_, err := s.CreateSamlSetting(ctx, accessgen.CreateSamlSettingRequestObject{Body: &create})
			return err
		},
		"general get": func() error {
			_, err := s.GetSamlGeneralSettings(ctx, accessgen.GetSamlGeneralSettingsRequestObject{})
			return err
		},
		"general set": func() error {
			_, err := s.UpdateSamlGeneralSettings(ctx, accessgen.UpdateSamlGeneralSettingsRequestObject{
				Body: &accessgen.UpdateSamlGeneralSettingsJSONRequestBody{Enable: false},
			})
			return err
		},
		"get": func() error {
			_, err := s.GetSamlSettingByName(ctx, accessgen.GetSamlSettingByNameRequestObject{Name: name})
			return err
		},
		"replace": func() error {
			_, err := s.UpdateSamlSetting(ctx, accessgen.UpdateSamlSettingRequestObject{Name: name, Body: &body})
			return err
		},
		"delete": func() error {
			_, err := s.DeleteSamlSetting(ctx, accessgen.DeleteSamlSettingRequestObject{Name: name})
			return err
		},
	}
	for op, call := range calls {
		t.Run(op, func(t *testing.T) {
			if got := errStatus(call()); got != 403 {
				t.Fatalf("status %d, want 403", got)
			}
		})
	}
	for _, kind := range []configdoc.ConfigKind{configdoc.ConfigSAML, configdoc.ConfigSAMLGeneral} {
		if docs, err := db.Configs().List(t.Context(), kind); err != nil || len(docs) != 0 {
			t.Fatalf("a refused handler left %d %s documents (%v)", len(docs), kind, err)
		}
	}
}
