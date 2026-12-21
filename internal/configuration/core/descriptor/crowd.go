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

// crowdSection is security.crowdSettings, the singleton Access also serves at
// /access/api/v1/crowd. It is written through access's CrowdSettings, so the
// descriptor and the Access API store one document (CRWD-01, research 06
// "security"). The settings are stored and inert until Crowd login lands.
const crowdSection = "crowdSettings"

// crowdStrings and crowdFlags map the descriptor's camelCase keys, as JFrog's
// YAML security page spells them, to the change's fields. noAutoUserCreation
// is the one inverted key and is handled apart.
var (
	crowdStrings = map[string]func(*accessapi.CrowdChange) **string{
		"serverUrl":            func(c *accessapi.CrowdChange) **string { return &c.ServerURL },
		"applicationName":      func(c *accessapi.CrowdChange) **string { return &c.ApplicationName },
		"customCookieTokenKey": func(c *accessapi.CrowdChange) **string { return &c.CustomCookieTokenKey },
	}
	crowdFlags = map[string]func(*accessapi.CrowdChange) **bool{
		"enableIntegration":          func(c *accessapi.CrowdChange) **bool { return &c.EnableIntegration },
		"useDefaultProxy":            func(c *accessapi.CrowdChange) **bool { return &c.UseDefaultProxy },
		"allowUserToAccessProfile":   func(c *accessapi.CrowdChange) **bool { return &c.AllowUserToAccessProfile },
		"directAuthentication":       func(c *accessapi.CrowdChange) **bool { return &c.DirectAuthentication },
		"overrideAllGroupsUponLogin": func(c *accessapi.CrowdChange) **bool { return &c.OverrideAllGroupsUponLogin },
	}
)

// crowdNames rewrites the Access API's field names in a refusal into the
// descriptor's.
var crowdNames = strings.NewReplacer(
	"session_validation_interval", "sessionValidationInterval",
	"custom_cookie_token_key", "customCookieTokenKey",
	"server_url", "serverUrl",
)

// parseCrowd reads security.crowdSettings. An omitted key keeps the stored
// value; password null keeps the stored password and every other null is
// refused, as no Crowd field has a documented null [I]. The bare `enable` key
// of JFrog's template is refused: its page does not say what it means
// (ruling R14).
func parseCrowd(security map[string]any, p *Patch) error {
	v, present := security[crowdSection]
	if !present {
		return nil
	}
	where := "security." + crowdSection
	entry, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("%w: %s must be a mapping", ErrInvalid, where)
	}
	ch := accessapi.CrowdChange{}
	for _, name := range slices.Sorted(maps.Keys(entry)) {
		if err := crowdField(where+"."+name, name, entry[name], &ch); err != nil {
			return err
		}
	}
	p.Crowd = &ch
	return nil
}

func crowdField(where, name string, value any, ch *accessapi.CrowdChange) error {
	switch {
	case name == "enable":
		return fmt.Errorf("%w: %s is not supported; use enableIntegration", ErrInvalid, where)
	case name == "password":
		if value == nil {
			return nil
		}
		return setString(where, value, &ch.Password)
	case name == "noAutoUserCreation":
		var inverted *bool
		if err := setFlag(where, value, &inverted); err != nil {
			return err
		}
		auto := !*inverted
		ch.AutoUserCreation = &auto
		return nil
	case name == "sessionValidationInterval":
		if value == nil {
			return nullRefused(where)
		}
		n, ok := value.(int)
		if !ok {
			return fmt.Errorf("%w: %s must be a whole number", ErrInvalid, where)
		}
		n64 := int64(n)
		ch.SessionValidationInterval = &n64
		return nil
	case crowdStrings[name] != nil:
		if value == nil {
			return nullRefused(where)
		}
		return setString(where, value, crowdStrings[name](ch))
	case crowdFlags[name] != nil:
		return setFlag(where, value, crowdFlags[name](ch))
	}
	return fmt.Errorf("%w: %s: unknown field %s", ErrInvalid, "security."+crowdSection, name)
}

// planCrowd checks the patch's Crowd settings against the stored ones and
// records the outcome, before anything is written.
func planCrowd(ctx context.Context, d Deps, p *Patch, res *configapi.Result) error {
	if p.Crowd == nil {
		return nil
	}
	if d.Crowd == nil {
		return fmt.Errorf("security.crowdSettings: no Crowd binding: %w", kernel.ErrStore)
	}
	outcome, err := d.Crowd.Plan(ctx, *p.Crowd)
	if err != nil {
		return crowdError(err)
	}
	name := "security." + crowdSection
	switch outcome {
	case accessapi.CrowdCreated:
		res.Created = append(res.Created, name)
	case accessapi.CrowdUpdated:
		res.Updated = append(res.Updated, name)
	case accessapi.CrowdUnchanged:
		res.Unchanged = append(res.Unchanged, name)
	}
	return nil
}

// applyCrowd writes the patch's Crowd settings inside the patch's transaction.
func applyCrowd(ctx context.Context, d Deps, p *Patch) error {
	if p.Crowd == nil {
		return nil
	}
	if _, err := d.Crowd.Apply(ctx, *p.Crowd); err != nil {
		return crowdError(err)
	}
	return nil
}

// crowdError turns access's refusal into the descriptor's: ErrInvalid with
// the field in the descriptor's spelling.
func crowdError(err error) error {
	var refused *accessapi.CrowdInvalid
	if errors.As(err, &refused) {
		return fmt.Errorf("%w: security.crowdSettings: %s", ErrInvalid, crowdNames.Replace(refused.Error()))
	}
	return err
}
