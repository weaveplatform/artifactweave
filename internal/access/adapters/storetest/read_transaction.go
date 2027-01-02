package storetest

import (
	"context"
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// testReadTransaction holds what a permission evaluation relies on in
// port.Store's ReadTx: it sees every commit made before it, keeps no write,
// and inside a transaction reads that transaction's own writes.
func testReadTransaction(t *testing.T, s port.Store) {
	ctx := t.Context()
	admin := func(ctx context.Context) bool {
		t.Helper()
		var u model.User
		storekit.Must(t, s.ReadTx(ctx, func(ctx context.Context) error {
			if err := s.Projects().Guard(ctx); err != nil {
				return err //nolint:wrapcheck // the store owns this error
			}
			var err error
			u, err = s.Users().Get(ctx, "ann")
			return err //nolint:wrapcheck // the store owns this error
		}))
		return u.Admin
	}
	ann := model.User{Name: "ann", Admin: true}
	storekit.Must(t, s.Users().Create(ctx, ann))
	if !admin(ctx) {
		t.Fatal("a read transaction misses a committed user")
	}
	ann.Admin = false
	storekit.Must(t, s.Users().Update(ctx, ann))
	if admin(ctx) {
		t.Fatal("a read transaction sees a right that a commit took away")
	}

	storekit.WantErr(t, s.ReadTx(ctx, func(ctx context.Context) error {
		//nolint:wrapcheck // the store owns this error
		return s.Tx(ctx, func(context.Context) error { t.Error("a nested transaction ran"); return nil })
	}), tx.ErrReadOnly)
	// The SQL stores refuse the write; the in-memory one cannot tell it from a
	// read and takes it back.
	if err := s.ReadTx(ctx, func(ctx context.Context) error {
		return s.Users().Create(ctx, model.User{Name: "bob"}) //nolint:wrapcheck // the store owns this error
	}); err != nil && !errors.Is(err, tx.ErrReadOnly) {
		t.Fatalf("a write in a read transaction = %v, want tx.ErrReadOnly", err)
	}
	_, err := s.Users().Get(ctx, "bob")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.Must(t, s.Users().Create(ctx, model.User{Name: "bob"}))

	storekit.Must(t, s.Tx(ctx, func(ctx context.Context) error {
		ann.Admin = true
		if err := s.Users().Update(ctx, ann); err != nil {
			return err //nolint:wrapcheck // the store owns this error
		}
		if !admin(ctx) {
			t.Error("a joined read transaction misses the transaction's own write")
		}
		ann.Email = "ann@example.com"
		return s.Users().Update(ctx, ann) //nolint:wrapcheck // the store owns this error
	}))
	if got := storekit.Get[model.User](t)(s.Users().Get(ctx, "ann")); !got.Admin || got.Email != ann.Email {
		t.Fatalf("user after a transaction with a joined read = %+v, want both writes", got)
	}
}
