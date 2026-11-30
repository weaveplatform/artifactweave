package access_test

import (
	"context"
	"errors"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitTokenKeysBinding: the binding shares this instance's key,
// imports, lists and drops a peer's, and registers rotation callbacks.
func TestUnitTokenKeysBinding(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	keys := w.api.TokenKeys
	own, err := keys.Shared(ctx)
	if err != nil || len(own) != 1 {
		t.Fatalf("Shared = %+v, %v", own, err)
	}
	const peer = "jfrt@00000000-0000-4000-8000-0000000000aa"
	must(t, keys.Import(ctx, peer, own))
	if got, err := keys.Imported(ctx, peer); err != nil || len(got) != 1 || got[0].Kid != own[0].Kid {
		t.Fatalf("Imported = %+v, %v", got, err)
	}
	if err := keys.Import(ctx, peer, []accessapi.TokenKey{{Kid: "k"}}); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("Import of a bad key = %v, want ErrInvalid", err)
	}
	must(t, keys.Drop(ctx, peer))
	if got, err := keys.Imported(ctx, peer); err != nil || len(got) != 0 {
		t.Fatalf("Imported after Drop = %+v, %v", got, err)
	}
	called := false
	keys.OnRotate(func(context.Context) { called = true })
	if called {
		t.Error("OnRotate ran its callback before a rotation")
	}
}
