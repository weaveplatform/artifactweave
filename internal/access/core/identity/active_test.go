package identity_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/identity"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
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

// TestUnitDeactivateRevokesOnTransitionOnly: tokens go exactly when a user
// becomes disabled, and never on a write that leaves the status as it was or
// enables the user (P22 ruling R5, owner decision 50). EndSessions runs once
// for such a write, after the outermost transaction commits, and never for
// one that rolls back (P22 ruling R15).
func TestUnitDeactivateRevokesOnTransitionOnly(t *testing.T) {
	ctx := context.Background()
	type world struct {
		s     *identity.Service
		db    *inmem.Store
		ended []string
	}
	setup := func(t *testing.T, from model.UserStatus) *world {
		t.Helper()
		w := &world{}
		w.s, w.db = newService(t)
		w.s.EndSessions = func(user string) { w.ended = append(w.ended, user) }
		for _, name := range []string{"eve", "other"} {
			if _, err := w.s.PutUser(ctx, newUser(name, authn.ReadersGroup), "Eve-pass1"); err != nil {
				t.Fatal(err)
			}
		}
		u, err := w.db.Users().Get(ctx, "eve")
		if err != nil {
			t.Fatal(err)
		}
		u.Status = from
		if err := w.db.Users().Update(ctx, u); err != nil {
			t.Fatal(err)
		}
		// A subject keeps the spelling it was issued with, and a transient
		// token names the user too.
		for id, tok := range map[string]model.Token{
			"access":    {Subject: "jfac@svc/users/eve"},
			"minted":    {Subject: "jfac@svc/users/Eve"},
			"encrypted": {Subject: "jfac@svc/users/eve", Purpose: model.TokenPurposeEncryptedPassword},
			"other":     {Subject: "jfac@svc/users/other"},
		} {
			tok.ID = id
			if err := w.db.Tokens().Create(ctx, tok); err != nil {
				t.Fatal(err)
			}
		}
		return w
	}
	tokens := func(t *testing.T, w *world) []string {
		t.Helper()
		var ids []string
		for _, id := range []string{"access", "encrypted", "minted", "other"} {
			if _, err := w.db.Tokens().Get(ctx, id); err == nil {
				ids = append(ids, id)
			} else if !errors.Is(err, kernel.ErrNotFound) {
				t.Fatal(err)
			}
		}
		return ids
	}
	all := []string{"access", "encrypted", "minted", "other"}

	for _, c := range []struct {
		from    model.UserStatus
		active  bool
		want    model.UserStatus
		revokes bool
	}{
		{model.UserEnabled, false, model.UserDisabled, true},
		{model.UserInvited, false, model.UserDisabled, true},
		{model.UserLocked, false, model.UserDisabled, true},
		{model.UserDisabled, false, model.UserDisabled, false},
		{model.UserEnabled, true, model.UserEnabled, false},
		{model.UserDisabled, true, model.UserEnabled, false},
		{model.UserLocked, true, model.UserLocked, false},
		{model.UserInvited, true, model.UserInvited, false},
	} {
		w := setup(t, c.from)
		if _, err := w.s.SetUserActive(ctx, "EVE", c.active); err != nil {
			t.Fatal(c.from, c.active, err)
		}
		if u, _ := w.db.Users().Get(ctx, "eve"); u.Status != c.want {
			t.Errorf("%s, active %v: stored %s, want %s", c.from, c.active, u.Status, c.want)
		}
		got := tokens(t, w)
		if c.revokes {
			if !slices.Equal(got, []string{"other"}) {
				t.Errorf("%s, active %v: tokens left %v, want only the other user's", c.from, c.active, got)
			}
			// The folded name, once, with no caller transaction.
			if !slices.Equal(w.ended, []string{"eve"}) {
				t.Errorf("%s, active %v: sessions ended for %v, want eve once", c.from, c.active, w.ended)
			}
			continue
		}
		if !slices.Equal(got, all) {
			t.Errorf("%s, active %v: tokens left %v, want all", c.from, c.active, got)
		}
		if len(w.ended) != 0 {
			t.Errorf("%s, active %v: sessions ended for %v", c.from, c.active, w.ended)
		}
	}

	t.Run("built-in users", func(t *testing.T) {
		w := setup(t, model.UserEnabled)
		for _, name := range []string{authn.AdminUser, "Admin", kernel.AnonymousUser} {
			if err := w.db.Tokens().Create(ctx, model.Token{ID: "t-" + name, Subject: "jfac@svc/users/" + name}); err != nil {
				t.Fatal(err)
			}
			if _, err := w.s.SetUserActive(ctx, name, false); !errors.Is(err, identity.ErrProtected) {
				t.Errorf("%s: %v, want ErrProtected", name, err)
			}
			if _, err := w.db.Tokens().Get(ctx, "t-"+name); err != nil {
				t.Errorf("%s: its token went: %v", name, err)
			}
		}
		if len(w.ended) != 0 {
			t.Errorf("sessions ended for %v", w.ended)
		}
	})

	// Inside a caller's transaction, as SCIM's writes run it: nothing ends
	// until that transaction commits, and nothing at all when it fails.
	for _, op := range map[string]func(w *world, ctx context.Context) error{
		"deactivate": func(w *world, ctx context.Context) error { _, err := w.s.SetUserActive(ctx, "eve", false); return err },
		"delete":     func(w *world, ctx context.Context) error { return w.s.DeleteUser(ctx, "Eve") },
	} {
		w := setup(t, model.UserEnabled)
		if err := w.db.Tx(ctx, func(ctx context.Context) error {
			if err := op(w, ctx); err != nil {
				return err
			}
			if len(w.ended) != 0 {
				t.Errorf("sessions ended inside the caller's transaction: %v", w.ended)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(w.ended, []string{"eve"}) {
			t.Errorf("after the commit sessions ended for %v, want eve once", w.ended)
		}

		w = setup(t, model.UserEnabled)
		if err := w.db.Tx(ctx, func(ctx context.Context) error {
			if err := op(w, ctx); err != nil {
				return err
			}
			return errBoom
		}); !errors.Is(err, errBoom) {
			t.Fatal(err)
		}
		if len(w.ended) != 0 {
			t.Errorf("a write that rolled back ended sessions for %v", w.ended)
		}
		if u, err := w.db.Users().Get(ctx, "eve"); err != nil || u.Status != model.UserEnabled {
			t.Errorf("a write that rolled back stored %s, %v", u.Status, err)
		}
		if got := tokens(t, w); !slices.Equal(got, all) {
			t.Errorf("a write that rolled back left tokens %v", got)
		}
	}

	// A failing token deletion fails the deactivation and ends nothing.
	for _, fail := range []string{"tokens.list", "tokens.delete"} {
		w := setup(t, model.UserEnabled)
		f := &faulty{Store: w.db, fail: fail}
		fs := &identity.Service{Store: f, Hash: cheap, EndSessions: w.s.EndSessions}
		if changed, err := fs.SetUserActive(ctx, "eve", false); !errors.Is(err, errBoom) || changed {
			t.Errorf("%s failing: %v, %v", fail, changed, err)
		}
		if u, _ := w.db.Users().Get(ctx, "eve"); u.Status != model.UserEnabled {
			t.Errorf("%s failing: stored %s", fail, u.Status)
		}
		if got := tokens(t, w); !slices.Equal(got, all) || len(w.ended) != 0 {
			t.Errorf("%s failing: tokens %v, sessions ended for %v", fail, got, w.ended)
		}
	}
}
