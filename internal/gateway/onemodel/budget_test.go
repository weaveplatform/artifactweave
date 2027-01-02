package onemodel

import (
	"context"
	"errors"
	"testing"
)

// TestUnitLoadAlone: a load that waits for another leaves when its request
// is cancelled, and the next one starts when the running one has ended.
func TestUnitLoadAlone(t *testing.T) {
	ctx, cancel := context.WithCancel(withBudget(t.Context()))
	done, err := loadAlone(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := loadAlone(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled wait: %v, want context.Canceled", err)
	}
	done()
	if done, err = loadAlone(context.WithoutCancel(ctx)); err != nil {
		t.Fatal(err)
	}
	done()
}
