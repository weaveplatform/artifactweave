package dockerhttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/virtual"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// The actions of the Docker token specification, and the scope of the
// catalog.
const (
	actionPull   = "pull"
	actionPush   = "push"
	actionDelete = "delete"
	actionAll    = "*"

	scopeRepository = "repository"
	scopeRegistry   = "registry"
	catalogScope    = "registry:catalog:*"
)

// TokenIssuer signs registry tokens. IssueRegistry is accessapi.Tokens',
// which satisfies it, with that contract's errors, which the token endpoint
// answers as they come.
type TokenIssuer interface {
	IssueRegistry(
		ctx context.Context,
		r accessapi.RegistryTokenRequest,
	) (accessapi.IssuedToken, error)
	// EncryptedPassword is what a config.json entry carries for a caller
	// that sent its password (writeAuth).
	EncryptedPassword(ctx context.Context, p kernel.Principal) (string, error)
}

// registerToken registers the token endpoint, GET on the realm
// (decision 0005). Without an issuer the endpoint stays unimplemented.
func (g *Registry) registerToken() {
	if g.tokens != nil {
		g.handle(KindToken, http.MethodGet, g.serveToken)
	}
}

// tokenResponse is the token endpoint's body: Docker's token
// specification, with token and access_token equal for clients that read
// either (research 17).
type tokenResponse struct {
	Token       string `json:"token"`
	AccessToken string `json:"access_token"`
	ExpiresIn   int64  `json:"expires_in"`
	IssuedAt    string `json:"issued_at"`
}

// serveToken issues a registry token to the caller for the scopes it asks
// for, each with only the actions the caller's permissions allow; scopes
// it may not use are left out rather than refused, as Docker's
// specification has it, so the registry then answers the request that
// needed them. account, client_id, offline_token and service are ignored.
func (g *Registry) serveToken(w http.ResponseWriter, r *http.Request, q Request) {
	p, ok := kernel.FromContext(r.Context())
	if !ok {
		// Only a server built without authentication gets here.
		Write(w, Errorf(http.StatusUnauthorized, CodeUnauthorized, "authentication required"))
		return
	}
	realm := q.RepoKey
	if strings.EqualFold(realm, nullRealm) {
		realm = ""
	}
	access := kernel.RegistryAccess{Realm: realm}
	for _, raw := range r.URL.Query()["scope"] {
		for _, s := range strings.Fields(raw) {
			grant, err := g.grant(r.Context(), p, realm, s)
			if err != nil {
				g.writeErr(w, r, err)
				return
			}
			if len(grant.Actions) > 0 {
				access.Grants = append(access.Grants, grant)
			}
		}
	}
	username := p.Name
	if p.Anonymous {
		username = kernel.AnonymousUser
	}
	// The token keeps the caller's scope, so it never acts more broadly than
	// the credential behind it, and an OIDC-exchanged caller's identity, so
	// a transient or synthetic user it names need not be stored. It is bound
	// to the stored token behind the caller, which a registry token caller
	// passes on, so revoking that token ends it too.
	parent := p.TokenID
	if p.Registry != nil {
		parent = p.TokenParent
	}
	issued, err := g.tokens.IssueRegistry(r.Context(), accessapi.RegistryTokenRequest{
		Username: username, ExpiresIn: lifetime(p, time.Now()), Access: access,
		Scope: p.Scope, Identity: p.Identity, Parent: parent,
	})
	if err != nil {
		g.writeErr(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	//nolint:gosec // G117: issuing the token to its holder is the endpoint's purpose
	_ = json.NewEncoder(w).Encode(tokenResponse{
		Token: issued.AccessToken, AccessToken: issued.AccessToken, ExpiresIn: issued.ExpiresIn,
		IssuedAt: issued.IssuedAt.UTC().Format(time.RFC3339),
	})
}

// lifetime is a registry token's: an hour, or what remains of the token
// that obtained it when that is less, so a token never outlives the
// credential behind it. A token that obtained one has a second left at
// least, as it verified.
func lifetime(p kernel.Principal, now time.Time) time.Duration {
	d := accessapi.RegistryTokenExpiry
	if !p.TokenExpires.IsZero() {
		d = min(d, p.TokenExpires.Sub(now).Truncate(time.Second))
	}
	return max(d, time.Second)
}

// grant answers one requested scope: type:name:actions, the name holding
// no colon but the type maybe one, as repository(plugin) does. What the
// caller may not do is dropped; an unknown type or a malformed scope
// grants nothing.
func (g *Registry) grant(
	ctx context.Context,
	p kernel.Principal,
	realm, scope string,
) (kernel.RegistryGrant, error) {
	rest, acts, ok := cutLast(scope, ":")
	typ, name, ok2 := cutLast(rest, ":")
	if !ok || !ok2 || name == "" {
		return kernel.RegistryGrant{}, nil
	}
	want := requested(acts)
	var allowed []string
	switch {
	case typ == scopeRegistry && name == "catalog":
		// The catalog lists only what the caller may read, so the scope
		// itself withholds nothing.
		allowed = []string{actionAll}
		want = allowed
	case typ == scopeRepository:
		var err error
		if allowed, err = g.allowedOn(ctx, realm, name); err != nil {
			return kernel.RegistryGrant{}, err
		}
	}
	got := kernel.RegistryGrant{Type: typ, Name: name}
	for _, a := range want {
		if slices.Contains(allowed, a) && heldBy(p.Registry, realm, typ, name, a) {
			got.Actions = append(got.Actions, a)
		}
	}
	return got, nil
}

// requested expands a scope's actions: * is pull, push and delete. Unknown
// actions are dropped and each is kept once, in the specification's order.
func requested(acts string) []string {
	var out []string
	for a := range strings.SplitSeq(acts, ",") {
		if a == actionAll {
			return []string{actionPull, actionPush, actionDelete}
		}
		if slices.Contains([]string{actionPull, actionPush, actionDelete}, a) &&
			!slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

// allowedOn is what the caller may do with the image a scope's name
// names: pull with Read, push with Deploy, delete with Delete on the
// image's folder or anything in it (research 23 section 4). Under a realm
// the name may be the image alone (the Artifactory prefix, a subdomain) or
// begin with the realm's key (the repository path, whose challenge names the
// realm too), so both readings count; the registry checks the caller's permissions on
// the image it actually addresses on every request, whichever it was.
func (g *Registry) allowedOn(ctx context.Context, realm, name string) ([]string, error) {
	type target struct{ key, image string }
	var targets []target
	if key, image, ok := strings.Cut(name, "/"); realm == "" && ok {
		targets = append(targets, target{key, image})
	} else if realm != "" {
		targets = append(targets, target{realm, name})
		if ok && strings.EqualFold(key, realm) {
			targets = append(targets, target{realm, image})
		}
	}
	d, _ := accessapi.DeciderFrom(ctx)
	var allowed []string
	for _, t := range targets {
		if !ValidName(t.image) {
			continue
		}
		c, found, err := g.lookup(ctx, t.key)
		if err != nil {
			return nil, err
		}
		if !found || d == nil {
			continue
		}
		resourceRepo := port.Target(c)
		for a, need := range map[string]accessapi.Actions{
			actionPull: accessapi.ActionRead, actionPush: accessapi.ActionWrite,
			actionDelete: accessapi.ActionDelete,
		} {
			ok := d.AllowsFolder(accessapi.ResourceArtifact, resourceRepo, t.image, need)
			if c.Class == repo.Virtual {
				switch a {
				case actionPull:
					ok, err = virtualAllows(ctx, g.store.Repos(), c, func(m repo.Config) bool { return readsInImage(d, m, t.image) })
				case actionPush:
					var target repo.Config
					target, err = virtual.DeployTarget(ctx, g.store.Repos(), c)
					ok = err == nil && d.Allows(accessapi.ResourceArtifact, port.Target(target), t.image+"/", need)
					if errors.Is(err, virtual.ErrNoDeployTarget) {
						err = nil
					}
				default:
					ok = false
				}
				if err != nil {
					return nil, err //nolint:wrapcheck // member/deployment lookup identifies its failure
				}
			}
			if ok && !slices.Contains(allowed, a) {
				allowed = append(allowed, a)
			}
		}
	}
	return allowed, nil
}

// heldBy reports whether a registry token that obtains another holds the
// action itself, so that a token never mints a broader one; any other
// credential holds every action its permissions allow.
func heldBy(have *kernel.RegistryAccess, realm, typ, name, action string) bool {
	if have == nil {
		return true
	}
	if !strings.EqualFold(have.Realm, realm) {
		return false
	}
	return slices.ContainsFunc(have.Grants, func(g kernel.RegistryGrant) bool {
		return g.Type == typ && strings.EqualFold(g.Name, name) &&
			(slices.Contains(g.Actions, action) || slices.Contains(g.Actions, actionAll))
	})
}

// cutLast is strings.Cut at the last sep.
func cutLast(s, sep string) (before, after string, ok bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}
