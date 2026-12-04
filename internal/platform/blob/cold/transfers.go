package cold

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

const transferTTL = 5 * time.Minute

// ErrTransferBusy is retryable. Another process holds the cold digest for
// staging, reading, repair or collection.
var ErrTransferBusy = fmt.Errorf("cold digest in use: %w", kernel.ErrConflict)

var (
	errTransferFinished = errors.New("cold transfer finished")
	errTransferExpired  = fmt.Errorf("cold transfer lease expired: %w", kernel.ErrConflict)
)

// Transfers coordinates cold I/O on a digest across processes. All cold
// operations use the same lease namespace, independent of hot storage.
type Transfers struct {
	Leases work.LeaseStore
}

// With holds the digest for a transfer outside a metadata transaction. A
// lease renewal failure cancels the transfer and invalidates its result.
func (t Transfers) With(ctx context.Context, sha string, fn func(context.Context) error) (err error) {
	lease, err := t.take(ctx, sha)
	if err != nil {
		return err
	}

	run, cancel := context.WithCancelCause(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(transferTTL / 4)
		defer ticker.Stop()
		for {
			select {
			case <-run.Done():
				return
			case <-ticker.C:
				renewed, err := t.renew(run, lease)
				if err != nil {
					cancel(err)
					return
				}
				lease = renewed
			}
		}
	}()
	defer func() {
		cancel(errTransferFinished)
		<-done
		if cause := context.Cause(run); !errors.Is(cause, errTransferFinished) {
			err = errors.Join(err, cause)
		} else if !time.Now().Before(lease.Expires) {
			err = errors.Join(err, errTransferExpired)
		}
		_ = t.release(ctx, lease)
	}()
	return fn(run)
}

func (t Transfers) take(ctx context.Context, sha string) (work.Lease, error) {
	if err := blob.ValidateSHA256(sha); err != nil {
		return work.Lease{}, fmt.Errorf("cold transfer: %w", err)
	}
	id, err := blob.NewUploadID()
	if err != nil {
		return work.Lease{}, fmt.Errorf("cold transfer holder: %w", err)
	}
	lease := work.Lease{
		Name: "cold-transfer:" + sha, Holder: id, Task: "cold blob transfer",
		Acquired: time.Now(),
	}
	return t.renew(ctx, lease)
}

func (t Transfers) renew(ctx context.Context, lease work.Lease) (work.Lease, error) {
	now := time.Now()
	previous := lease.Expires
	if !previous.IsZero() && !now.Before(previous) {
		return lease, errTransferExpired
	}
	lease.Expires = now.Add(transferTTL)
	ctx, cancel := context.WithTimeout(ctx, transferTTL/4)
	defer cancel()
	held, err := t.Leases.Acquire(ctx, lease, now)
	if err != nil {
		return lease, fmt.Errorf("acquire %s: %w", lease.Name, err)
	}
	if !held {
		return lease, fmt.Errorf("%s: %w", lease.Name, ErrTransferBusy)
	}
	if !previous.IsZero() && !time.Now().Before(previous) {
		return lease, errTransferExpired
	}
	return lease, nil
}

func (t Transfers) release(ctx context.Context, lease work.Lease) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := t.Leases.Release(ctx, lease.Name, lease.Holder); err != nil {
		return fmt.Errorf("release %s: %w", lease.Name, err)
	}
	return nil
}
