package oidcidp

import (
	"crypto/sha256"
	"errors"
	"sync"
	"time"
)

const (
	// maxStates bounds the flows in flight, as ID-03 bounds its pending
	// sign-ins: one record per state the approval page handed a provider.
	maxStates = 1024
	// stateLifetime is the aw_sso_state cookie's and the pending sign-in's
	// 300 seconds (research 44, XR-14): a record outliving its state could
	// never be completed.
	stateLifetime = 5 * time.Minute
)

// errFull refuses a sign-in while maxStates flows are in flight.
var errFull = errors.New("oauth sign-in: too many sign-ins in flight")

// record is what a callback needs of the flow Redirect started: the
// provider and the settings revision it was started under, which callback
// path its type returns to, and the PKCE verifier and nonce, which never
// leave this process.
type record struct {
	provider, revision, kind string
	verifier, nonce          string
	expires                  time.Time
}

// states holds the records, keyed by the SHA-256 of their state, so a
// memory dump holds no state a browser could replay.
type states struct {
	mu sync.Mutex
	m  map[[sha256.Size]byte]record
}

func newStates() *states { return &states{m: map[[sha256.Size]byte]record{}} }

// put records rec under state, dropping expired records first.
func (s *states) put(now time.Time, state string, rec record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, r := range s.m {
		if !now.Before(r.expires) {
			delete(s.m, k)
		}
	}
	if len(s.m) >= maxStates {
		return errFull
	}
	rec.expires = now.Add(stateLifetime)
	s.m[sha256.Sum256([]byte(state))] = rec
	return nil
}

// take removes state's record and returns it while it is live. It is
// removed before any call to the provider, so a second callback with the
// same state, concurrent or later, finds nothing.
func (s *states) take(now time.Time, state string) (record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := sha256.Sum256([]byte(state))
	r, ok := s.m[k]
	delete(s.m, k)
	return r, ok && now.Before(r.expires)
}
