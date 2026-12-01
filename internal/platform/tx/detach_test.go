package tx_test

import (
	"context"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

type (
	scopedKey struct{}
	plainKey  struct{}
)

func (scopedKey) TransactionScoped() {}

// WithoutTx hides what ctx carries under a transaction-scoped key and keeps
// everything else, and a value bound after it is seen again: a transaction
// begun with the detached context is the new one's own.
func TestUnitWithoutTxHidesOnlyTransactionScopedValues(t *testing.T) {
	ctx := context.WithValue(context.WithValue(t.Context(), scopedKey{}, "old"), plainKey{}, "kept")
	detached := tx.WithoutTx(ctx)
	if v := detached.Value(scopedKey{}); v != nil {
		t.Errorf("the detached context still carries %v", v)
	}
	if v := detached.Value(plainKey{}); v != "kept" {
		t.Errorf("the detached context lost a plain value: %v", v)
	}
	if v := context.WithValue(detached, scopedKey{}, "new").Value(scopedKey{}); v != "new" {
		t.Errorf("a value bound after detaching = %v; want new", v)
	}
	if err := tx.BeforeCommit(detached, func(context.Context) error { return nil }); err == nil {
		t.Error("BeforeCommit accepted work on a detached context")
	}
}
