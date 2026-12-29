package storetest

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// testTrustedKeyByAlias: TrustedKeyByAlias finds a key by its exact alias
// and by no other case, never finds a key stored without an alias, sees a
// key ensured as well as created, and stops finding a deleted one.
func testTrustedKeyByAlias(t *testing.T, s port.Store) {
	ctx := context.Background()
	ks := s.Keys()
	signer, lower := trustedKey(1, "k1", "Evidence-Signer"), trustedKey(2, "k2", "evidence-signer")
	storekit.Must(t, ks.CreateTrustedKey(ctx, signer))
	// Aliases that differ only in case are two aliases.
	_, added, err := ks.EnsureTrustedKey(ctx, lower)
	storekit.Must(t, err)
	if !added {
		t.Fatal("an alias that differs in case was taken")
	}
	storekit.Must(t, ks.CreateTrustedKey(ctx, trustedKey(3, "k3", "")))
	storekit.Must(t, ks.CreateTrustedKey(ctx, trustedKey(4, "k4", "")))

	storekit.Same(t, "TrustedKeyByAlias", signer,
		storekit.Get[model.TrustedKey](t)(ks.TrustedKeyByAlias(ctx, "Evidence-Signer")))
	storekit.Same(t, "TrustedKeyByAlias in lower case", lower,
		storekit.Get[model.TrustedKey](t)(ks.TrustedKeyByAlias(ctx, "evidence-signer")))
	for _, alias := range []string{"EVIDENCE-SIGNER", "Evidence-Signe", "Evidence-Signer ", "%", "k1", ""} {
		got, err := ks.TrustedKeyByAlias(ctx, alias)
		storekit.WantErr(t, err, kernel.ErrNotFound)
		if got.Kid != "" {
			t.Errorf("TrustedKeyByAlias(%q) returned key %q with its error", alias, got.Kid)
		}
	}

	// Inside a transaction it reads the transaction's own writes.
	storekit.Must(t, s.Tx(ctx, func(ctx context.Context) error {
		if err := ks.CreateTrustedKey(ctx, trustedKey(5, "k5", "in-tx")); err != nil {
			return fmt.Errorf("create inside the transaction: %w", err)
		}
		got, err := ks.TrustedKeyByAlias(ctx, "in-tx")
		if err != nil || got.Kid != "k5" {
			return fmt.Errorf("TrustedKeyByAlias inside the transaction = %q, %w", got.Kid, err)
		}
		return nil
	}))

	storekit.Must(t, ks.DeleteTrustedKey(ctx, "k1"))
	_, err = ks.TrustedKeyByAlias(ctx, "Evidence-Signer")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.Same(t, "TrustedKeyByAlias after another key's delete", lower,
		storekit.Get[model.TrustedKey](t)(ks.TrustedKeyByAlias(ctx, "evidence-signer")))
}

// testTrustedKeyEnsure: EnsureTrustedKey stores a key under a free alias,
// answers the stored key for a taken one without an error, and inside a
// transaction leaves it usable for the writes after it.
//
//nolint:wrapcheck // Tx callbacks hand the store's errors back unchanged for the checks
func testTrustedKeyEnsure(t *testing.T, s port.Store) {
	ctx := context.Background()
	ks := s.Keys()
	first := trustedKey(1, "k1", "edge")
	got, added, err := ks.EnsureTrustedKey(ctx, first)
	storekit.Must(t, err)
	if !added || got != first {
		t.Fatalf("EnsureTrustedKey of a free alias = %+v, %v; want the key as given, inserted", got, added)
	}
	got, added, err = ks.EnsureTrustedKey(ctx, trustedKey(2, "k2", "edge"))
	storekit.Must(t, err)
	if added {
		t.Fatal("EnsureTrustedKey of a taken alias reported an insert")
	}
	storekit.Same(t, "EnsureTrustedKey of a taken alias", first, got)
	_, err = ks.TrustedKey(ctx, "k2")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, _, err = ks.EnsureTrustedKey(ctx, trustedKey(3, "k1", "other"))
	storekit.WantErr(t, err, kernel.ErrConflict)

	after := trustedKey(5, "k5", "after")
	storekit.Must(t, s.Tx(ctx, func(ctx context.Context) error {
		if _, _, err := ks.EnsureTrustedKey(ctx, trustedKey(4, "k4", "edge")); err != nil {
			return err
		}
		return ks.CreateTrustedKey(ctx, after)
	}))
	storekit.Same(t, "TrustedKeys", []model.TrustedKey{first, after},
		storekit.Get[[]model.TrustedKey](t)(ks.TrustedKeys(ctx)))
}

// testTrustedKeyEnsureConcurrent: writers that ensure one alias, each in a
// transaction of its own, while another transaction holds the alias's
// uncommitted insert, all answer that key once it commits, and each can
// still write and commit. A unique violation caught inside the transaction
// would have aborted it on PostgreSQL (#2130).
//
//nolint:wrapcheck // Tx callbacks hand the store's errors back unchanged for the checks
func testTrustedKeyEnsureConcurrent(t *testing.T, s port.Store) {
	ctx := context.Background()
	ks := s.Keys()
	const writers = 4
	held := trustedKey(1, "held", "edge")
	inserted, release := make(chan struct{}), make(chan struct{})
	holder := make(chan error, 1)
	go func() {
		holder <- s.Tx(ctx, func(ctx context.Context) error {
			defer close(inserted)
			if _, _, err := ks.EnsureTrustedKey(ctx, held); err != nil {
				return err
			}
			inserted <- struct{}{}
			<-release
			return nil
		})
	}()
	<-inserted

	var (
		wg    sync.WaitGroup
		got   [writers]model.TrustedKey
		added [writers]bool
		errs  [writers]error
	)
	for i := range writers {
		wg.Go(func() {
			errs[i] = s.Tx(ctx, func(ctx context.Context) error {
				var err error
				got[i], added[i], err = ks.EnsureTrustedKey(ctx, trustedKey(i+2, fmt.Sprintf("w%d", i), "edge"))
				if err != nil {
					return err
				}
				return ks.CreateTrustedKey(ctx, trustedKey(i+10, fmt.Sprintf("after%d", i), fmt.Sprintf("after%d", i)))
			})
		})
	}
	// Long enough for the writers to wait on the alias's row (PostgreSQL)
	// or on the one writer (SQLite, memory) before the holder commits; a
	// writer that arrives later reads the committed key, which passes too.
	time.Sleep(200 * time.Millisecond)
	close(release)
	storekit.Must(t, <-holder)
	wg.Wait()
	for i := range writers {
		if errs[i] != nil {
			t.Fatalf("writer %d: %v", i, errs[i])
		}
		if added[i] {
			t.Errorf("writer %d reported an insert under a held alias", i)
		}
		storekit.Same(t, fmt.Sprintf("writer %d key", i), held, got[i])
	}
	if all := storekit.Get[[]model.TrustedKey](t)(ks.TrustedKeys(ctx)); len(all) != writers+1 {
		t.Fatalf("TrustedKeys = %d rows, want %d", len(all), writers+1)
	}
}
