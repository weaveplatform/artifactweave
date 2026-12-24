package identity_test

import (
	"context"
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/identity"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitSetUserActive: the eight cells of status and wanted state (owner
// decision 50). False disables whatever is not disabled; true enables only a
// disabled user and never unlocks; changed is true exactly when the stored
// status changed, and nothing else of the user does. An unknown name is not
// found and the built-in users are protected, in any letter case.
func TestUnitSetUserActive(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		from    model.UserStatus
		active  bool
		want    model.UserStatus
		changed bool
	}{
		{model.UserEnabled, false, model.UserDisabled, true},
		{model.UserInvited, false, model.UserDisabled, true},
		{model.UserLocked, false, model.UserDisabled, true},
		{model.UserDisabled, false, model.UserDisabled, false},
		{model.UserEnabled, true, model.UserEnabled, false},
		{model.UserInvited, true, model.UserInvited, false},
		{model.UserLocked, true, model.UserLocked, false},
		{model.UserDisabled, true, model.UserEnabled, true},
	} {
		s, db := newService(t)
		if _, err := s.PutUser(ctx, newUser("eve", authn.ReadersGroup), "Eve-pass1"); err != nil {
			t.Fatal(err)
		}
		before, err := db.Users().Get(ctx, "eve")
		if err != nil {
			t.Fatal(err)
		}
		before.Status = c.from
		if err := db.Users().Update(ctx, before); err != nil {
			t.Fatal(err)
		}
		// The name is folded like every other user name.
		changed, err := s.SetUserActive(ctx, "EVE", c.active)
		if err != nil || changed != c.changed {
			t.Errorf("%s, active %v: changed %v, %v; want %v", c.from, c.active, changed, err, c.changed)
		}
		after, err := db.Users().Get(ctx, "eve")
		if err != nil {
			t.Fatal(err)
		}
		if after.Status != c.want {
			t.Errorf("%s, active %v: stored %s, want %s", c.from, c.active, after.Status, c.want)
		}
		after.Status = before.Status
		if after.Email != before.Email || after.Admin != before.Admin || string(after.PasswordHash) != string(before.PasswordHash) ||
			len(after.Groups) != len(before.Groups) || !after.Created.Equal(before.Created) {
			t.Errorf("%s, active %v: more than the status changed: %+v, was %+v", c.from, c.active, after, before)
		}
	}

	s, db := newService(t)
	for _, active := range []bool{false, true} {
		if changed, err := s.SetUserActive(ctx, "nobody", active); !errors.Is(err, kernel.ErrNotFound) || changed {
			t.Errorf("an unknown name, active %v: %v, %v; want ErrNotFound", active, changed, err)
		}
		for _, name := range []string{authn.AdminUser, "Admin", kernel.AnonymousUser, "ANONYMOUS"} {
			before, err := db.Users().Get(ctx, model.FoldUsername(name))
			if err != nil {
				t.Fatal(err)
			}
			changed, err := s.SetUserActive(ctx, name, active)
			if !errors.Is(err, identity.ErrProtected) || !errors.Is(err, identity.ErrInvalid) || changed {
				t.Errorf("%s, active %v: %v, %v; want ErrProtected", name, active, changed, err)
			}
			if after, _ := db.Users().Get(ctx, before.Name); after.Status != before.Status {
				t.Errorf("%s, active %v: the status became %s", name, active, after.Status)
			}
		}
	}

	// A store that fails the write reports no change.
	f := &faulty{Store: db}
	fs := &identity.Service{Store: f, Hash: cheap}
	if _, err := s.PutUser(ctx, newUser("eve"), "Eve-pass1"); err != nil {
		t.Fatal(err)
	}
	f.fail = "users.update"
	if changed, err := fs.SetUserActive(ctx, "eve", false); !errors.Is(err, errBoom) || changed {
		t.Errorf("a failing write: %v, %v; want the store's error and no change", changed, err)
	}
	if u, _ := db.Users().Get(ctx, "eve"); u.Status != model.UserEnabled {
		t.Errorf("a failing write stored %s", u.Status)
	}
}
