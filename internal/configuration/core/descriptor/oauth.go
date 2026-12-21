package descriptor

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	configapi "github.com/weaveplatform/artifactweave/internal/configuration/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// oauthSection is security.oauthSettings, the OAuth SSO provider settings
// that GET /artifactory/api/oauth reads back. The section is written through
// access's OAuthSettings. The settings are stored and read by nothing until
// sign-in lands (OAUTH-01; research 05, "OAuth SSO settings").
const oauthSection = "oauthSettings"

// oauthProvidersField is the provider mapping. A present one is the complete
// provider set [I]: artifactory_oauth_settings deletes by sending
// oauthProvidersSettings: {} and drops a provider by leaving it out of the
// mapping, and neither would otherwise reach the stored providers, so the
// next refresh would plan a change.
const oauthProvidersField = "oauthProvidersSettings"

// oauthSwitches and oauthProviderStrings map the descriptor's camelCase
// fields, as the artifactory_oauth_settings resource's YAML spells them, to
// the change's fields. The mapping is explicit so a field the access
// contract adds cannot reach the descriptor unnoticed.
var (
	oauthSwitches = map[string]func(*accessapi.OAuthChange) **bool{
		"enableIntegration":        func(c *accessapi.OAuthChange) **bool { return &c.EnableIntegration },
		"persistUsers":             func(c *accessapi.OAuthChange) **bool { return &c.PersistUsers },
		"allowUserToAccessProfile": func(c *accessapi.OAuthChange) **bool { return &c.AllowUserToAccessProfile },
	}
	oauthProviderStrings = map[string]func(*accessapi.OAuthProviderChange) **string{
		"providerType": func(c *accessapi.OAuthProviderChange) **string { return &c.Type },
		"id":           func(c *accessapi.OAuthProviderChange) **string { return &c.ClientID },
		"secret":       func(c *accessapi.OAuthProviderChange) **string { return &c.Secret },
		"apiUrl":       func(c *accessapi.OAuthProviderChange) **string { return &c.APIURL },
		"authUrl":      func(c *accessapi.OAuthProviderChange) **string { return &c.AuthURL },
		"tokenUrl":     func(c *accessapi.OAuthProviderChange) **string { return &c.TokenURL },
		"domain":       func(c *accessapi.OAuthProviderChange) **string { return &c.Domain },
	}
)

// parseOAuth reads security.oauthSettings. The whole section set to null is
// refused, as every named section's is: Artifactory has no documented form
// that deletes it, and the provider's delete sends false switches and an
// empty provider mapping instead. A provider entry set to null deletes it.
//
// yaml.v3 writes the untagged fields of the provider's structs under their
// lower-cased names, so a body it marshals also carries availabletypes and
// providers (always empty) under oauthSettings, and name under each provider;
// those are accepted when empty or equal to the key and otherwise refused.
func parseOAuth(security map[string]any, p *Patch) error {
	v, present := security[oauthSection]
	if !present {
		return nil
	}
	where := "security." + oauthSection
	if v == nil {
		return nullRefused(where)
	}
	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("%w: %s must be a mapping", ErrInvalid, where)
	}
	ch := &accessapi.OAuthChange{}
	for _, name := range slices.Sorted(maps.Keys(m)) {
		field := where + "." + name
		switch {
		case name == "availabletypes" || name == "providers":
			if !emptyValue(m[name]) {
				return fmt.Errorf("%w: %s is not applied: it is read-only output and must be empty or null", ErrInvalid, field)
			}
		case name == oauthProvidersField:
			set, err := oauthProviders(field, m[name])
			if err != nil {
				return err
			}
			ch.Providers = &set
		case oauthSwitches[name] != nil:
			if err := setFlag(field, m[name], oauthSwitches[name](ch)); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%w: %s: unknown field %s", ErrInvalid, where, name)
		}
	}
	p.OAuth = ch
	return nil
}

// emptyValue reports whether v is null, an empty list or an empty mapping.
func emptyValue(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case []any:
		return len(t) == 0
	case map[string]any:
		return len(t) == 0
	}
	return false
}

func oauthProviders(where string, v any) (map[string]*accessapi.OAuthProviderChange, error) {
	if v == nil {
		return nil, fmt.Errorf(
			"%w: %s cannot be null; use {} to delete every provider and null on one provider to delete it",
			ErrInvalid, where,
		)
	}
	entries, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: %s must be a mapping of names to providers", ErrInvalid, where)
	}
	out := make(map[string]*accessapi.OAuthProviderChange, len(entries))
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		switch entry := entries[name].(type) {
		case nil:
			out[name] = nil
		case map[string]any:
			pc, err := oauthProvider(where+"."+name, name, entry)
			if err != nil {
				return nil, err
			}
			out[name] = pc
		default:
			return nil, fmt.Errorf("%w: %s.%s must be a mapping or null", ErrInvalid, where, name)
		}
	}
	return out, nil
}

func oauthProvider(where, key string, entry map[string]any) (*accessapi.OAuthProviderChange, error) {
	pc := &accessapi.OAuthProviderChange{}
	for _, name := range slices.Sorted(maps.Keys(entry)) {
		value, field := entry[name], where+"."+name
		switch {
		case name == "name":
			// The resource's untagged Name field repeats the key; another
			// value is refused rather than read as a rename.
			if value != nil && value != key {
				return nil, fmt.Errorf("%w: %s %v does not match the provider's key %s", ErrInvalid, field, value, key)
			}
		case name == "enabled":
			if err := setFlag(field, value, &pc.Enabled); err != nil {
				return nil, err
			}
		case name == "basicUrl":
			return nil, fmt.Errorf(
				"%w: %s is not applied: token acquisition through GitHub basic authentication is not planned",
				ErrInvalid, field,
			)
		case oauthProviderStrings[name] != nil:
			if err := setString(field, value, oauthProviderStrings[name](pc)); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("%w: %s: unknown field %s", ErrInvalid, where, name)
		}
	}
	return pc, nil
}

// oauthLabel is the section's entry in a descriptor result.
const oauthLabel = "security." + oauthSection

// planOAuth checks the patch's OAuth settings against the stored ones and
// records the outcome. It runs with every other section's checks, before
// anything is written.
func planOAuth(ctx context.Context, d Deps, p *Patch, res *configapi.Result) error {
	if p.OAuth == nil {
		return nil
	}
	if d.OAuth == nil {
		return fmt.Errorf("%s: no OAuth binding: %w", oauthLabel, kernel.ErrStore)
	}
	r, err := d.OAuth.Plan(ctx, *p.OAuth)
	if err != nil {
		return oauthError(err)
	}
	changed := r.General != accessapi.OAuthUnchanged
	for _, o := range r.Providers {
		changed = changed || o != accessapi.OAuthUnchanged
	}
	if changed {
		res.Updated = append(res.Updated, oauthLabel)
	} else {
		res.Unchanged = append(res.Unchanged, oauthLabel)
	}
	return nil
}

// applyOAuth writes the patch's OAuth settings inside the patch's transaction.
func applyOAuth(ctx context.Context, d Deps, p *Patch) error {
	if p.OAuth == nil {
		return nil
	}
	if _, err := d.OAuth.Apply(ctx, *p.OAuth); err != nil {
		return fmt.Errorf("%s: %w", oauthLabel, oauthError(err))
	}
	return nil
}

// oauthError turns access's refusal into the descriptor's: ErrInvalid and the
// field named in full. The service already uses the descriptor's field names.
func oauthError(err error) error {
	var refused *accessapi.OAuthInvalid
	if !errors.As(err, &refused) {
		return err
	}
	path := oauthLabel
	if refused.Provider != "" {
		path += "." + oauthProvidersField + "." + refused.Provider
	}
	if refused.Field != "" {
		path += "." + refused.Field
	}
	return fmt.Errorf("%w: %s %s", ErrInvalid, path, refused.Reason)
}
