package descriptor

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	configapi "github.com/weaveplatform/artifactweave/internal/configuration/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// httpSSOSection is security.httpSsoSettings, the singleton Access also
// serves at /access/api/v1/httpsso (HSSO-01, research 06 "security"). It is
// written through access's HTTPSSOSettings, so both surfaces store one
// document. The reverse proxies trusted to assert a user are the application
// setting http_sso.trusted_proxies and never part of the descriptor: a
// descriptor is an administrator's input, and an API-managed trust list
// would let any admin-token holder trust the whole internet.
const httpSSOSection = "httpSsoSettings"

// httpSSOFlags maps the descriptor's camelCase fields, as JFrog's security
// YAML page spells them, to the change's. noAutoUserCreation is the inverse
// of the change's AutoCreateUser and is handled in httpSSOFields. The
// mapping is explicit so a field one surface adds cannot reach the other
// unnoticed.
var httpSSOFlags = map[string]func(*accessapi.HTTPSSOChange) **bool{
	"httpSsoProxied":           func(c *accessapi.HTTPSSOChange) **bool { return &c.Proxied },
	"allowUserToAccessProfile": func(c *accessapi.HTTPSSOChange) **bool { return &c.AllowUserToAccessProfile },
	"syncLdapGroups":           func(c *accessapi.HTTPSSOChange) **bool { return &c.SyncLDAPGroups },
}

// httpSSONames rewrites the Access API's field names in a refusal into the
// descriptor's.
var httpSSONames = strings.NewReplacer(
	"remote_user_request_variable", "remoteUserRequestVariable", "http_sso_proxied", "httpSsoProxied")

// parseHTTPSSO reads security.httpSsoSettings. Every field is optional and
// an omitted one keeps what is stored; a null anywhere is refused, as no
// field has a documented null that resets it [I]. An empty mapping changes
// nothing.
func parseHTTPSSO(security map[string]any, p *Patch) error {
	v, present := security[httpSSOSection]
	if !present {
		return nil
	}
	where := "security." + httpSSOSection
	entry, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("%w: %s must be a mapping", ErrInvalid, where)
	}
	if len(entry) == 0 {
		return nil
	}
	var ch accessapi.HTTPSSOChange
	for _, name := range slices.Sorted(maps.Keys(entry)) {
		if err := httpSSOField(where+"."+name, name, entry[name], &ch); err != nil {
			return err
		}
	}
	p.HTTPSSO = &ch
	return nil
}

func httpSSOField(where, name string, value any, ch *accessapi.HTTPSSOChange) error {
	switch {
	case name == "remoteUserRequestVariable":
		if value == nil {
			return nullRefused(where)
		}
		s, ok := value.(string)
		if !ok {
			return fmt.Errorf("%w: %s must be a string", ErrInvalid, where)
		}
		ch.RemoteUserRequestVariable = &s
		return nil
	case name == "noAutoUserCreation":
		// The inverse of Access's auto_create_user: its default false means
		// users are created on first login.
		var no *bool
		if err := setFlag(where, value, &no); err != nil {
			return err
		}
		create := !*no
		ch.AutoCreateUser = &create
		return nil
	case httpSSOFlags[name] != nil:
		return setFlag(where, value, httpSSOFlags[name](ch))
	}
	return fmt.Errorf("%w: %s: unknown field %s", ErrInvalid, strings.TrimSuffix(where, "."+name), name)
}

// planHTTPSSO checks the patch's settings against the stored ones and
// records the outcome, before anything is written.
func planHTTPSSO(ctx context.Context, d Deps, p *Patch, res *configapi.Result) error {
	if p.HTTPSSO == nil {
		return nil
	}
	if d.HTTPSSO == nil {
		return fmt.Errorf("security.httpSsoSettings: no HTTP SSO binding: %w", kernel.ErrStore)
	}
	out, err := d.HTTPSSO.Plan(ctx, *p.HTTPSSO)
	if err != nil {
		return httpSSOError(err)
	}
	name := "security." + httpSSOSection
	switch out {
	case accessapi.HTTPSSOCreated:
		res.Created = append(res.Created, name)
	case accessapi.HTTPSSOUpdated:
		res.Updated = append(res.Updated, name)
	case accessapi.HTTPSSOUnchanged:
		res.Unchanged = append(res.Unchanged, name)
	}
	return nil
}

// applyHTTPSSO writes the patch's settings inside the patch's transaction.
func applyHTTPSSO(ctx context.Context, d Deps, p *Patch) error {
	if p.HTTPSSO == nil {
		return nil
	}
	if _, err := d.HTTPSSO.Apply(ctx, *p.HTTPSSO); err != nil {
		return fmt.Errorf("security.httpSsoSettings: %w", httpSSOError(err))
	}
	return nil
}

// httpSSOError turns access's refusal into the descriptor's: ErrInvalid and
// the field in the descriptor's spelling.
func httpSSOError(err error) error {
	var refused *accessapi.HTTPSSOInvalid
	if errors.As(err, &refused) {
		return fmt.Errorf("%w: security.httpSsoSettings: %s", ErrInvalid, httpSSONames.Replace(refused.Error()))
	}
	return err
}
