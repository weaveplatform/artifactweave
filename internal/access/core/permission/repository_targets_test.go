package permission_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/permission"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
)

// failingTargets fails WithTarget for one target, or every Update.
type failingTargets struct {
	port.PermissionStore
	target string
	update bool
}

func (f failingTargets) WithTarget(ctx context.Context, target string) ([]model.Permission, error) {
	if target == f.target {
		return nil, errBoom
	}
	return f.PermissionStore.WithTarget(ctx, target) //nolint:wrapcheck // test double
}

func (f failingTargets) Update(ctx context.Context, p model.Permission) error {
	if f.update {
		return errBoom
	}
	return f.PermissionStore.Update(ctx, p) //nolint:wrapcheck // test double
}

// TestUnitForgetRepositoryFailures: a read or write the cleanup cannot make
// fails the delete, whose transaction then keeps every target.
func TestUnitForgetRepositoryFailures(t *testing.T) {
	ctx := context.Background()
	st := inmem.New()
	if err := st.Permissions().Create(ctx, model.Permission{Name: "p", Resources: map[api.ResourceType]model.Resource{
		api.ResourceArtifact: {Targets: map[string]model.Target{"up-cache": {}}},
	}}); err != nil {
		t.Fatal(err)
	}
	for name, perms := range map[string]failingTargets{
		"the key's read":         {PermissionStore: st.Permissions(), target: "up"},
		"the cache form's read":  {PermissionStore: st.Permissions(), target: "up-cache"},
		"the permission's write": {PermissionStore: st.Permissions(), update: true},
	} {
		if err := permission.ForgetRepository(ctx, perms, "up", false, time.Now()); !errors.Is(err, errBoom) {
			t.Errorf("%s failing: ForgetRepository = %v", name, err)
		}
	}
}
