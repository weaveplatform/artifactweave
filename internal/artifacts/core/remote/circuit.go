package remote

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// State returns the repository's upstream availability state as the
// circuit judges it under the credential revision, without writing it back:
// a state recorded under another revision loses its Smart negotiation,
// connection failures and cooldowns, and a repository whose assumed-offline
// period is zero or less is never offline. A read of another host
// (Resource.SeparateHost) has no state: it always gets an available
// upstream, and nothing is read or recorded. A store error comes back
// wrapped.
func (p *Policy) State(
	ctx context.Context,
	q source.Request,
	revision string,
) (model.RemoteSourceState, error) {
	if q.Resource.SeparateHost {
		return model.RemoteSourceState{SettingsRevision: revision}, nil
	}
	slot := p.Recorder.begin(q.Repo.Key)
	defer p.Recorder.end(q.Repo.Key, slot)
	return p.state(ctx, q, revision, slot)
}

func (p *Policy) state(ctx context.Context, q source.Request, revision string, slot *circuitSample) (model.RemoteSourceState, error) {
	state, err := p.Store.RemoteCache().State(ctx, q.Repo.Key)
	if err != nil {
		return state, fmt.Errorf("read remote availability: %w", err)
	}
	if state.SettingsRevision != revision {
		state.Smart = nil
		state.ConnectionFailures = 0
		state.OfflineUntil = time.Time{}
		state.RetryAfterUntil = time.Time{}
		state.SettingsRevision = revision
	}
	if q.Repo.AssumedOfflinePeriodSecs != nil && *q.Repo.AssumedOfflinePeriodSecs <= 0 {
		state.ConnectionFailures = 0
		state.OfflineUntil = time.Time{}
	}
	if p.Recorder != nil {
		p.Recorder.state(ctx, q.Repo.Key, slot, state, p.Now)
	}
	return state, nil
}

// Cooldown refuses an upstream exchange while state holds one off, by the
// policy's clock: a 429 *source.HTTPError carrying the rest of a Retry-After
// pause, or a 502 connectivity failure while the upstream is assumed
// offline. It returns nil when the exchange may go ahead. The policy's
// reads of a file answer an assumed-offline upstream before they ask it
// (offline); the 502 is what a folder listing, a search's metadata read, a
// POST query and Smart Remote's own exchanges, its discovery and its
// property and statistics requests, are refused with.
func (p *Policy) Cooldown(state model.RemoteSourceState) error {
	now := p.now()
	if state.RetryAfterUntil.After(now) {
		return &source.HTTPError{
			Status:     429,
			Kind:       source.FailureKindHTTP,
			RetryAfter: state.RetryAfterUntil.Sub(now),
		}
	}
	if state.OfflineUntil.After(now) {
		return &source.HTTPError{Status: 502, Kind: source.FailureKindConnectivity}
	}
	return nil
}

// assumedOffline reports whether state holds the upstream assumed offline,
// by the policy's clock.
func (p *Policy) assumedOffline(state model.RemoteSourceState) bool {
	return state.OfflineUntil.After(p.now())
}

// AssumedOffline reports whether the upstream of q's repository is assumed
// offline now, under the repository's current credential revision. A read
// of the options or of the state that fails reports false, leaving the
// read that follows to meet the same failure.
func (p *Policy) AssumedOffline(ctx context.Context, q source.Request) bool {
	if p.Options == nil {
		return false
	}
	opts, err := p.Options(ctx, q.Repo)
	if err != nil {
		return false
	}
	state, err := p.State(ctx, q, opts.Revision)
	return err == nil && p.assumedOffline(state)
}

// offline answers a read of key while the upstream is assumed offline,
// without asking it: e, the copy the cache holds, however old, or
// source.ErrAssumedOffline when it holds none. 7.161.26's
// RemoteRepoBase.internalGetInfo asks isOffline, which covers the assumed
// offline state, before the upstream, and returns an expired cached
// resource ("Repository is offline but the resource exists in the local
// cache") or "<key>: is assumed offline, '<key>:<path>' is not found at
// '<path>'.". Neither hardFail nor the copy's Cache-Control is read there:
// 7.x reads hardFail only for an exception of its own request
// (handleGenericException), and never reads an upstream's Cache-Control.
func (p *Policy) offline(key model.RemoteCacheKey, e model.RemoteCacheEntry) (fillResult, error) {
	if e.Blob.Checksums.SHA256 != "" && e.NegativeUntil.IsZero() {
		return fillResult{key: key, entry: e, result: "stale"}, nil
	}
	return fillResult{key: key}, source.ErrAssumedOffline
}

func (p *Policy) changeState(
	ctx context.Context,
	q source.Request,
	permit source.Permit,
	revision string,
	change func(*model.RemoteSourceState),
) error {
	if q.Resource.SeparateHost {
		return nil
	}
	// Recording the outcome is bounded local bookkeeping, even when the
	// upstream consumed its deadline. It never initiates another network call.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	slot := p.Recorder.begin(q.Repo.Key)
	defer p.Recorder.end(q.Repo.Key, slot)
	err := p.Store.Tx(ctx, func(tx context.Context) error {
		state, err := p.state(tx, q, revision, slot)
		if err != nil {
			return err
		}
		if state.Source != permit.Identity {
			return kernel.ErrConflict
		}
		wasOffline := !state.OfflineUntil.IsZero()
		change(&state)
		if err := p.Store.RemoteCache().PutState(tx, q.Repo.Key, state); err != nil {
			return err //nolint:wrapcheck // stateFault below preserves the store verdict
		}
		if p.Recorder != nil {
			// PutState commits the next revision. A rollback must leave both
			// the gauge and the transition counts at their previous values.
			state.Revision++
			p.Store.AfterCommit(tx, func() {
				p.Recorder.state(ctx, q.Repo.Key, slot, state, p.Now)
				if offline := !state.OfflineUntil.IsZero(); offline != wasOffline {
					to := "online"
					if offline {
						to = "offline"
					}
					p.Recorder.transition(ctx, q.Repo.Key, to, 1)
				}
			})
		}
		return nil
	})
	if err != nil {
		return PolicyError(stateFault(ctx, err))
	}
	return nil
}

// stateFault is err, a failed read or write of the repository's
// availability state, marked as the server's storage fault when a
// statement the store ran failed (kernel.ErrStore): the read answers 500
// "internal error" and the router logs it, as a failed store call
// elsewhere in a remote read does (#1470), where it answered 502 as the
// upstream's failure. It passes through PolicyError as it is and the
// circuit does not count it. A store's verdict, such as kernel.ErrConflict
// for a source replaced since the permit, is left to answer as it did. 7.x
// keeps this state in memory, so no source says what a failed write of it
// answers [I] (https://github.com/weaveplatform/artifactweave/issues/1489).
func stateFault(ctx context.Context, err error) error {
	if !errors.Is(err, kernel.ErrStore) {
		return err
	}
	return item.MarkStorageFault(ctx, err, err) //nolint:wrapcheck // the store's own error, marked
}

// RecordFailure counts err against the repository's circuit when it is a
// connectivity or timeout *source.HTTPError, and ignores any other error.
// The tenth failure in a row marks the upstream offline for the
// assumed-offline period, 300 seconds when unset, and each failure after
// that starts the period again; a period of zero or less clears the count
// instead. The write is its own short transaction, bounded
// even when ctx has ended, and its error is classified by PolicyError:
// source.ErrSuperseded when the permit's source identity is no longer
// current.
func (p *Policy) RecordFailure(
	ctx context.Context,
	q source.Request,
	permit source.Permit,
	revision string,
	err error,
) error {
	var failure *source.HTTPError
	if !errors.As(err, &failure) ||
		(failure.Kind != source.FailureKindConnectivity && failure.Kind != source.FailureKindTimeout) {
		return nil
	}
	seconds := 300
	if q.Repo.AssumedOfflinePeriodSecs != nil {
		seconds = *q.Repo.AssumedOfflinePeriodSecs
	}
	return p.changeState(ctx, q, permit, revision, func(s *model.RemoteSourceState) {
		if seconds <= 0 {
			s.ConnectionFailures = 0
			s.OfflineUntil = time.Time{}
			return
		}
		if !s.OfflineUntil.IsZero() || s.ConnectionFailures >= 9 {
			s.ConnectionFailures = 10
			s.OfflineUntil = p.now().Add(time.Duration(seconds) * time.Second)
		} else {
			s.ConnectionFailures++
		}
	})
}

// RecordResponse records that the upstream answered: any status clears the
// connection failures and cooldowns, and a 429 starts a Retry-After pause
// (from 1 to 300 seconds) that Cooldown then enforces. It writes as
// RecordFailure does, with the same errors.
func (p *Policy) RecordResponse(
	ctx context.Context,
	q source.Request,
	permit source.Permit,
	revision string,
	res *http.Response,
) error {
	return p.changeState(ctx, q, permit, revision, func(s *model.RemoteSourceState) {
		// Any HTTP response proves connectivity; authentication and application
		// failures keep their status and never become a connection outage.
		s.ConnectionFailures = 0
		s.OfflineUntil = time.Time{}
		s.RetryAfterUntil = time.Time{}
		if res.StatusCode == 429 {
			s.RetryAfterUntil = p.now().Add(RetryAfter(res.Header.Get("Retry-After"), p.now()))
		}
	})
}
