package memtx_test

import (
	"context"
	"errors"
	"testing"

	platformtx "github.com/weaveplatform/artifactweave/internal/platform/tx"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

// TestUnitReadTxKeepsNothing: a root read transaction runs no middleware,
// refuses a nested Tx and before-commit work, and puts back what its function
// wrote past them, whether it returns or panics.
func TestUnitReadTxKeepsNothing(t *testing.T) {
	s := memtx.NewWithMiddleware(func(ctx context.Context, next func(context.Context) error) error {
		t.Error("the middleware ran")
		return next(ctx)
	})
	ctx := t.Context()
	ended := false
	err := s.ReadTx(ctx, func(ctx context.Context) error {
		if err := s.Tx(ctx, func(context.Context) error { t.Error("a nested transaction ran"); return nil }); !errors.Is(err, platformtx.ErrReadOnly) {
			t.Errorf("nested Tx = %v; want ErrReadOnly", err)
		}
		if err := platformtx.BeforeCommit(ctx, func(context.Context) error { return nil }); err == nil {
			t.Error("before-commit work was accepted")
		}
		s.AfterCommit(ctx, func() { ended = true })
		return s.ReadTx(ctx, func(ctx context.Context) error {
			return s.Do(ctx, func() error { items(s).Put("a", 1); return nil })
		})
	})
	if err != nil || !ended {
		t.Fatalf("ReadTx = %v, deferred function ran %t", err, ended)
	}
	func() {
		defer func() { _ = recover() }()
		_ = s.ReadTx(ctx, func(context.Context) error { items(s).Put("b", 1); panic("boom") })
	}()
	mustDo(t, s, func() error {
		if items(s).Has("a") || items(s).Has("b") {
			t.Error("a write in a read transaction was kept")
		}
		return nil
	})
}

// TestUnitReadTxJoinsATransaction: inside a transaction a read transaction
// sees its writes and leaves it able to write and commit.
func TestUnitReadTxJoinsATransaction(t *testing.T) {
	s := memtx.New()
	errRead := errors.New("read failed")
	err := s.Tx(t.Context(), func(ctx context.Context) error {
		items(s).Put("before", 1)
		if err := s.ReadTx(ctx, func(ctx context.Context) error {
			if !items(s).Has("before") {
				t.Error("the joined read misses the transaction's write")
			}
			if err := s.Tx(ctx, func(context.Context) error { return nil }); !errors.Is(err, platformtx.ErrReadOnly) {
				t.Errorf("Tx in a joined read = %v; want ErrReadOnly", err)
			}
			return errRead
		}); !errors.Is(err, errRead) {
			t.Errorf("joined ReadTx = %v; want its function's error", err)
		}
		return s.Tx(ctx, func(context.Context) error { items(s).Put("after", 1); return nil })
	})
	if err != nil {
		t.Fatal(err)
	}
	mustDo(t, s, func() error {
		if !items(s).Has("before") || !items(s).Has("after") {
			t.Error("the transaction's writes were not kept")
		}
		return nil
	})
}

// TestUnitReadTxCancelled: a read transaction waiting for the gate ends with
// its context, like every other call.
func TestUnitReadTxCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	wantCancelled(t, "ReadTx", memtx.New().ReadTx(ctx, func(context.Context) error { return nil }))
}
