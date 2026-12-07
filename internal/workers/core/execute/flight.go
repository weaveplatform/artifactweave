package execute

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// flight admits one execution per worker key at a time (decision 0026,
// Limits). It is per process: on PostgreSQL with several instances each
// instance admits one [I]; cross-node single flight is P35's.
type flight struct {
	mu    sync.Mutex
	slots map[string]*slot
}

// slot is one key's: ch holds a token while an execution runs, and users
// counts the holder and the waiters, so the slot is dropped with its last
// user.
type slot struct {
	ch    chan struct{}
	users int
}

// errSlotTimeout ends a wait for a slot that outlasted the queue timeout.
var errSlotTimeout = errors.New("the worker's execution slot stayed taken")

// acquire waits for key's slot until deadline. It returns the release
// function, errSlotTimeout when the deadline passed first, or ctx's error.
func (f *flight) acquire(ctx context.Context, key string, deadline time.Time) (func(), error) {
	f.mu.Lock()
	if f.slots == nil {
		f.slots = map[string]*slot{}
	}
	s := f.slots[key]
	if s == nil {
		s = &slot{ch: make(chan struct{}, 1)}
		f.slots[key] = s
	}
	s.users++
	f.mu.Unlock()
	done := func() {
		f.mu.Lock()
		if s.users--; s.users == 0 {
			delete(f.slots, key)
		}
		f.mu.Unlock()
	}
	// A free slot is taken even when the deadline has passed, as the pool
	// hands an idle helper to a caller whose wait is already over.
	select {
	case s.ch <- struct{}{}:
		return func() { <-s.ch; done() }, nil
	default:
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case s.ch <- struct{}{}:
		return func() { <-s.ch; done() }, nil
	case <-timer.C:
		done()
		return nil, errSlotTimeout
	case <-ctx.Done():
		done()
		return nil, fmt.Errorf("wait for the worker's execution slot: %w", context.Cause(ctx))
	}
}
