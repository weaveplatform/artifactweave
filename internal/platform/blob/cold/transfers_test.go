package cold

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

func TestUnitTransferRenewalFencesColdIO(t *testing.T) {
	lost := errors.New("lease store unavailable")
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "renewed"},
		{name: "renewal lost", err: lost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var leases []work.Lease
				var released string
				transfer := Transfers{Leases: transferLeaseStore{
					acquire: func(_ context.Context, lease work.Lease, _ time.Time) (bool, error) {
						leases = append(leases, lease)
						if len(leases) > 1 && tc.err != nil {
							return false, tc.err
						}
						return true, nil
					},
					release: func(ctx context.Context, _, holder string) error {
						if err := ctx.Err(); err != nil {
							return err
						}
						released = holder
						return nil
					},
				}}
				err := transfer.With(t.Context(), strings.Repeat("a", 64), func(ctx context.Context) error {
					// Let one renewal take place using the bubble's synthetic clock.
					timer := time.NewTimer(transferTTL/4 + time.Second)
					defer timer.Stop()
					select {
					case <-ctx.Done():
						return context.Cause(ctx)
					case <-timer.C:
						return nil
					}
				})
				if !errors.Is(err, tc.err) {
					t.Fatalf("transfer = %v, want %v", err, tc.err)
				}
				if len(leases) != 2 || leases[0].Holder != leases[1].Holder ||
					!leases[1].Expires.After(leases[0].Expires) || released != leases[0].Holder {
					t.Fatalf("invalid transfer lease lifecycle: %v, released %q", leases, released)
				}
			})
		})
	}
}

func TestUnitTransferCannotRenewAnExpiredLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		transfer := Transfers{Leases: transferLeaseStore{
			acquire: func(context.Context, work.Lease, time.Time) (bool, error) {
				time.Sleep(2 * time.Second)
				return true, nil
			},
		}}
		for _, remaining := range []time.Duration{0, time.Second} {
			lease := work.Lease{Name: "digest", Holder: "worker", Expires: time.Now().Add(remaining)}
			if _, err := transfer.renew(t.Context(), lease); !errors.Is(err, errTransferExpired) {
				t.Fatalf("renewal with %s remaining = %v, want expired", remaining, err)
			}
		}
	})
}

type transferLeaseStore struct {
	work.LeaseStore
	acquire func(context.Context, work.Lease, time.Time) (bool, error)
	release func(context.Context, string, string) error
}

func (s transferLeaseStore) Acquire(ctx context.Context, lease work.Lease, now time.Time) (bool, error) {
	return s.acquire(ctx, lease, now)
}

func (s transferLeaseStore) Release(ctx context.Context, name, holder string) error {
	return s.release(ctx, name, holder)
}
