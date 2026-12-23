package authn

import (
	"context"
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

var errAnonymousGuard = errors.New("guard refused")

// refusingGuard is a store whose project guard refuses.
type refusingGuard struct{ AnonymousAccessStore }

func (s refusingGuard) Projects() port.ProjectStore {
	return refusingProjects{s.AnonymousAccessStore.Projects()}
}

type refusingProjects struct{ port.ProjectStore }

func (refusingProjects) Guard(context.Context) error { return errAnonymousGuard }

// TestUnitSetAnonymousAccess: the switch AnonymousAllowed reads is written
// under the project guard in the caller's transaction; a refusing guard
// writes nothing and its error comes back as it is.
func TestUnitSetAnonymousAccess(t *testing.T) {
	ctx := t.Context()
	db := inmem.New()
	a, _ := newAuth(t, db, Options{})
	allowed := func(want bool) {
		t.Helper()
		if on, err := a.AnonymousAllowed(ctx); err != nil || on != want {
			t.Fatalf("AnonymousAllowed = %v, %v; want %v", on, err, want)
		}
	}
	if err := SetAnonymousAccess(ctx, db, true); err != nil {
		t.Fatal(err)
	}
	allowed(true)
	if err := SetAnonymousAccess(ctx, db, false); err != nil {
		t.Fatal(err)
	}
	allowed(false)

	errRollback := errors.New("roll back")
	err := db.Tx(ctx, func(ctx context.Context) error {
		if err := SetAnonymousAccess(ctx, db, true); err != nil {
			return err
		}
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatal(err)
	}
	allowed(false)

	fresh := inmem.New()
	err = SetAnonymousAccess(ctx, refusingGuard{fresh}, true)
	if err != errAnonymousGuard { //nolint:errorlint // the guard's error, returned as it is
		t.Fatalf("SetAnonymousAccess behind a refusing guard = %v, want the guard's error unwrapped", err)
	}
	var on bool
	if err := fresh.Settings().Get(ctx, settings.SettingAnonymousAccess, &on); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a refused write stored the setting: %v, %v", on, err)
	}
}
