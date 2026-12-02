package access

import (
	"context"
	"errors"
	"fmt"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/permission"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var _ accessapi.DestinationPermissions = destinationPermissions{}

// destinationPermissions binds Distribution's permissions to the
// destination sections of the stored permissions (decision 0023). The
// service has no repositories: a destination write validates only its own
// section, which names none.
type destinationPermissions struct{ st Store }

func (b destinationPermissions) svc() permission.Service { return permission.Service{Store: b.st} }

// reasoned is a refusal the contract states as a kernel sentinel whose
// text is only the reason, for a handler to show.
type reasoned struct {
	sentinel error
	reason   string
}

func (e reasoned) Error() string { return e.reason }
func (e reasoned) Unwrap() error { return e.sentinel }

// contractError maps the permission service's refusals to the contract's
// kernel sentinels, keeping the reason after the service's own sentinel.
func contractError(err error) error {
	for _, m := range []struct{ from, to error }{
		{permission.ErrNotFound, kernel.ErrNotFound},
		{permission.ErrInvalid, kernel.ErrInvalid},
	} {
		if errors.Is(err, m.from) {
			msg := err.Error()
			if _, rest, ok := strings.Cut(msg, m.from.Error()+": "); ok {
				msg = rest
			}
			return reasoned{sentinel: m.to, reason: msg}
		}
	}
	return err
}

func (b destinationPermissions) List(ctx context.Context) ([]accessapi.DestinationPermission, error) {
	ps, err := b.svc().List(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // List names itself
	}
	var out []accessapi.DestinationPermission
	for _, p := range ps {
		if d, ok := permission.DestinationOf(p); ok {
			out = append(out, d)
		}
	}
	return out, nil
}

func (b destinationPermissions) Get(ctx context.Context, name string) (accessapi.DestinationPermission, error) {
	p, err := b.svc().Get(ctx, name)
	if err != nil {
		return accessapi.DestinationPermission{}, contractError(err)
	}
	d, ok := permission.DestinationOf(p)
	if !ok {
		return accessapi.DestinationPermission{}, reasoned{
			sentinel: kernel.ErrNotFound,
			reason:   fmt.Sprintf("Permission '%s' has no destination resource", name),
		}
	}
	return d, nil
}

func (b destinationPermissions) Put(
	ctx context.Context,
	d accessapi.DestinationPermission,
) (accessapi.DestinationPermission, error) {
	if _, err := b.svc().PutDestination(ctx, d); err != nil {
		return accessapi.DestinationPermission{}, contractError(err)
	}
	return b.Get(ctx, d.Name)
}

func (b destinationPermissions) Delete(ctx context.Context, name string) error {
	return contractError(b.svc().DropResource(ctx, name, accessapi.ResourceDestination))
}

// Covers narrows a token-authenticated principal as the evaluator does
// (authz.analyse): a token scoped to a project, or to resources without
// applied permissions, reaches no destination; one scoped to groups acts
// through p.Groups alone, which Authorize already narrowed to them.
func (b destinationPermissions) Covers(
	ctx context.Context,
	p kernel.Principal,
	site, city, country string,
	action accessapi.Actions,
) (bool, error) {
	switch {
	case action == 0 || p.Anonymous:
		return false, nil
	case p.Admin:
		return true, nil
	}
	user := p.Name
	if p.IsTokenAuthenticated {
		if p.TokenProject != "" {
			return false, nil
		}
		identity, applied := false, false
		for _, e := range p.Scope.Entries {
			switch e.Kind {
			case kernel.ScopeUser, kernel.ScopeAdmin:
				identity, applied = true, true
			case kernel.ScopeGroups, kernel.ScopeRoles:
				applied = true
			}
		}
		if !applied {
			return false, nil
		}
		if !identity {
			user = ""
		}
	}
	//nolint:wrapcheck // CoversDestination names itself
	return b.svc().CoversDestination(ctx, user, p.Groups, site, city, country, action)
}
