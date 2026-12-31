package access_test

import (
	"context"
	"errors"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitEnsureKeypair: API().KeypairEnsurer stores a pair whose name is
// free and returns it as stored. A second call for the name stores nothing
// and returns the first pair, whatever it was given, which is how two first
// creations of one name agree; and an error of the store that is no
// conflict is returned as it is.
func TestUnitEnsureKeypair(t *testing.T) {
	world := newWorld(t)
	ctx := t.Context()
	ensurer := world.api.KeypairEnsurer
	first := accessapi.Keypair{
		Name: "default-lifecycle-key", Type: accessapi.KeypairRSA, Alias: "default-lifecycle-key",
		PublicKey: "first public", PrivateKey: "first private",
	}
	got, err := ensurer.EnsureKeypair(ctx, first)
	if err != nil || got != first {
		t.Fatalf("EnsureKeypair of a free name = %+v, %v; want the pair given", got, err)
	}
	second := first
	second.PublicKey, second.PrivateKey = "second public", "second private"
	got, err = ensurer.EnsureKeypair(ctx, second)
	if err != nil || got != first {
		t.Fatalf("EnsureKeypair of a taken name = %+v, %v; want the first pair", got, err)
	}
	all, err := world.st.Keys().Keypairs(ctx)
	if err != nil || len(all) != 1 || all[0] != first {
		t.Fatalf("stored pairs = %+v, %v; want the first alone", all, err)
	}
	stored, err := world.api.Keys.Keypair(ctx, first.Name)
	if err != nil || stored != first {
		t.Fatalf("Keys.Keypair = %+v, %v", stored, err)
	}

	other := first
	other.Name = "other"
	_, err = ensurer.EnsureKeypair(canceledContext(ctx), other)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("EnsureKeypair with a canceled context = %v, want the store's context.Canceled", err)
	}
	if _, err := world.st.Keys().Keypair(ctx, "other"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a refused EnsureKeypair stored the pair: %v", err)
	}
}
