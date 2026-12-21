package oauth

import (
	"errors"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
)

// TestUnitOAuthValidate has one case per service-level rule. Each refusal
// names the provider and the field in the descriptor's spelling, and a
// refused change writes nothing, not even the provider that precedes it.
func TestUnitOAuthValidate(t *testing.T) {
	with := func(f func(*accessapi.OAuthProviderChange)) map[string]*accessapi.OAuthProviderChange {
		pc := openID("id")
		f(pc)
		return map[string]*accessapi.OAuthProviderChange{"bad": pc}
	}
	google := func(f func(*accessapi.OAuthProviderChange)) map[string]*accessapi.OAuthProviderChange {
		return with(func(pc *accessapi.OAuthProviderChange) {
			pc.Type, pc.Domain = ptr(TypeGoogle), ptr("example.com")
			f(pc)
		})
	}
	for name, tc := range map[string]struct {
		ps    map[string]*accessapi.OAuthProviderChange
		field string
		why   string
	}{
		"unknown type":      {with(func(c *accessapi.OAuthProviderChange) { c.Type = ptr("Generic OpenID Connect") }), FieldType, "must be one of github, openId, google, cloudfoundry"},
		"no type":           {with(func(c *accessapi.OAuthProviderChange) { c.Type = nil }), FieldType, "must be one of"},
		"no id":             {with(func(c *accessapi.OAuthProviderChange) { c.ClientID = ptr("") }), FieldClientID, "is required"},
		"no secret":         {with(func(c *accessapi.OAuthProviderChange) { c.Secret = nil }), FieldSecret, "is required"},
		"empty secret":      {with(func(c *accessapi.OAuthProviderChange) { c.Secret = ptr("") }), FieldSecret, "must not be empty"},
		"no authUrl":        {with(func(c *accessapi.OAuthProviderChange) { c.AuthURL = nil }), FieldAuthURL, "is required"},
		"no tokenUrl":       {with(func(c *accessapi.OAuthProviderChange) { c.TokenURL = ptr("") }), FieldTokenURL, "is required"},
		"no apiUrl":         {with(func(c *accessapi.OAuthProviderChange) { c.APIURL = nil }), FieldAPIURL, "is required"},
		"plain http":        {with(func(c *accessapi.OAuthProviderChange) { c.AuthURL = ptr("http://idp.example.com/a") }), FieldAuthURL, "must be an https URL"},
		"upper-case local":  {with(func(c *accessapi.OAuthProviderChange) { c.TokenURL = ptr("http://LOCALHOST/t") }), FieldTokenURL, "must be an https URL"},
		"other scheme":      {with(func(c *accessapi.OAuthProviderChange) { c.APIURL = ptr("ftp://idp.example.com") }), FieldAPIURL, "must be an https URL"},
		"relative":          {with(func(c *accessapi.OAuthProviderChange) { c.AuthURL = ptr("/auth") }), FieldAuthURL, "absolute https URL with a host"},
		"no host":           {with(func(c *accessapi.OAuthProviderChange) { c.AuthURL = ptr("https:///auth") }), FieldAuthURL, "absolute https URL with a host"},
		"opaque":            {with(func(c *accessapi.OAuthProviderChange) { c.AuthURL = ptr("https:idp.example.com") }), FieldAuthURL, "absolute https URL with a host"},
		"credentials":       {with(func(c *accessapi.OAuthProviderChange) { c.TokenURL = ptr("https://u:p@idp.example.com") }), FieldTokenURL, "must not carry credentials"},
		"google no domain":  {google(func(c *accessapi.OAuthProviderChange) { c.Domain = ptr("") }), FieldDomain, "is required for a google provider"},
		"domain not google": {with(func(c *accessapi.OAuthProviderChange) { c.Domain = ptr("example.com") }), FieldDomain, "only for a google provider"},
		"slash in the name": {map[string]*accessapi.OAuthProviderChange{"a/b": openID("id")}, FieldName, "must not contain /"},
		"control in name":   {map[string]*accessapi.OAuthProviderChange{"a\x00b": openID("id")}, FieldName, "must not contain control characters"},
		"empty name":        {map[string]*accessapi.OAuthProviderChange{"": openID("id")}, FieldName, "is required"},
	} {
		t.Run(name, func(t *testing.T) {
			s, configs := newService(t)
			ps := tc.ps
			ps["aaa-valid"] = openID("fine") // sorts first: it must not be written either
			_, err := s.Apply(t.Context(), set(ps))
			var refused *accessapi.OAuthInvalid
			if !errors.As(err, &refused) || !errors.Is(err, kernel.ErrInvalid) {
				t.Fatalf("got %v, want a refusal", err)
			}
			if refused.Field != tc.field || !strings.Contains(refused.Reason, tc.why) || strings.Contains(err.Error(), secret) {
				t.Fatalf("refused %+v (%v), want %s %q", refused, err, tc.field, tc.why)
			}
			if all, _ := configs.List(t.Context(), configdoc.ConfigOAuth); len(all) != 0 {
				t.Fatalf("a refused change wrote %d providers", len(all))
			}
		})
	}
}

func TestUnitOAuthValidateAccepts(t *testing.T) {
	s, _ := newService(t)
	loop := func(c *accessapi.OAuthProviderChange) {
		c.AuthURL, c.TokenURL, c.APIURL = ptr("http://localhost:8080/a"), ptr("http://127.0.0.1/t"), ptr("http://[::1]:9/api")
	}
	g := openID("g")
	g.Type, g.Domain = ptr(TypeGoogle), ptr("example.com")
	cf, gh := openID("cf"), openID("gh")
	cf.Type, gh.Type = ptr(TypeCloudFoundry), ptr(TypeGitHub)
	loop(gh)
	ps := map[string]*accessapi.OAuthProviderChange{"g": g, "cf": cf, "gh": gh}
	if res := apply(t, s, set(ps)); len(res.Providers) != 3 {
		t.Fatalf("applied %v", res)
	}
	if _, p, _ := s.Settings(t.Context()); len(p) != 3 || p[1].Domain != "example.com" {
		t.Fatalf("stored %+v", p)
	}
	// A type change that leaves a stale domain is refused, not carried over.
	_, err := s.Apply(t.Context(), set(map[string]*accessapi.OAuthProviderChange{"g": {Type: ptr(TypeGitHub)}, "cf": {}, "gh": {}}))
	if err == nil || !strings.Contains(err.Error(), "domain") {
		t.Fatalf("type change kept a domain: %v", err)
	}
}

func TestUnitOAuthTypesAreNotWorkloadOIDC(t *testing.T) {
	if got := strings.Join(Types(), ","); got != "github,openId,google,cloudfoundry" {
		t.Fatalf("types %s", got)
	}
}
