package distribution

import (
	"context"
	"errors"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// sites covers the edges whose site it names, for the action it names, and
// fails for the site "broken".
type sites struct {
	accessapi.DestinationPermissions
	covered map[string]accessapi.Actions
	asked   []string
}

var errBroken = errors.New("store down")

func (s *sites) Covers(
	_ context.Context,
	_ kernel.Principal,
	site, _, _ string,
	action accessapi.Actions,
) (bool, error) {
	s.asked = append(s.asked, site)
	if site == "broken" {
		return false, errBroken
	}
	return s.covered[site].Has(action), nil
}

// TestUnitAuthoriserCheck: anonymous is unauthenticated, an administrator
// always passes, without permissions anyone else is refused, and with them
// every selected edge must be covered for the action.
func TestUnitAuthoriserCheck(t *testing.T) {
	ctx := t.Context()
	user := kernel.Principal{Name: "ann"}
	edges := func(names ...string) []model.DistributionTarget {
		out := make([]model.DistributionTarget, 0, len(names))
		for _, n := range names {
			out = append(out, model.DistributionTarget{SiteName: n})
		}
		return out
	}
	if err := (Authoriser{}).Check(ctx, kernel.Anonymous, edges("eu"), ActionDistribute); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Errorf("anonymous: %v", err)
	}
	if err := (Authoriser{}).Check(ctx, kernel.Principal{}, edges("eu"), ActionDistribute); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Errorf("no caller: %v", err)
	}
	if err := (Authoriser{}).Check(ctx, kernel.Principal{Name: "root", Admin: true}, edges("eu"), ActionDelete); err != nil {
		t.Errorf("admin: %v", err)
	}
	if err := (Authoriser{}).Check(ctx, user, edges("eu"), ActionDistribute); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("without permissions: %v", err)
	}
	perms := &sites{covered: map[string]accessapi.Actions{"eu-west": ActionDistribute, "eu-north": ActionDistribute}}
	a := Authoriser{Permissions: perms}
	if err := a.Check(ctx, user, edges("eu-west", "eu-north"), ActionDistribute); err != nil {
		t.Errorf("covered: %v", err)
	}
	if err := a.Check(ctx, user, edges("eu-west", "us-east"), ActionDistribute); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("one edge not covered: %v", err)
	}
	if err := a.Check(ctx, user, edges("eu-west"), ActionDelete); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("delete not granted: %v", err)
	}
	if err := a.Check(ctx, user, edges("broken"), ActionDistribute); !errors.Is(err, errBroken) {
		t.Errorf("failing check: %v", err)
	}
	if err := a.Check(ctx, user, nil, ActionDistribute); err != nil {
		t.Errorf("no edges: %v", err)
	}
}
