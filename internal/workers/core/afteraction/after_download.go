package afteraction

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// Index is the enabled-worker index (gate.Gate): Wants answers whether a
// worker of an action could select an artifact and Has whether any
// enabled worker of an action exists, both without a store read.
type Index interface {
	Wants(action, repoKey, path string) bool
	Has(action string) bool
}

// Dispatcher queues an after-action's runs (Service.Dispatch).
type Dispatcher interface {
	Dispatch(ctx context.Context, action, repoKey, class, itemPath string, payload json.RawMessage) error
}

// Downloads is the workers module's artapi.AfterHook (HOOK-09): the
// download routes hand it AFTER_DOWNLOAD and AFTER_DOWNLOAD_ERROR, which
// have no event since a download commits nothing. Wants answers from the
// index, so a download no worker wants costs map lookups; After encodes
// the payload and queues one workers.run-after item per matching worker
// through Dispatch, off the request, in a write of its own (decision 0033):
// the download is answered whether the queue takes the items or not.
type Downloads struct {
	Index    Index
	Dispatch Dispatcher
	// Limit is workers.payload_limit: a payload over it, or over
	// MaxDispatchPayload, loses its headers first.
	Limit int64
	// Log is artifactweave.workers; nil discards.
	Log *slog.Logger

	mu      sync.Mutex
	closed  bool
	pending sync.WaitGroup
}

var _ artapi.AfterHook = (*Downloads)(nil)

// errPayloadTooLarge is a payload no work item can hold.
var errPayloadTooLarge = errors.New(model.CodePayloadTooLarge)

func (d *Downloads) log() *slog.Logger {
	if d.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return d.Log
}

// Wants reports whether an enabled worker of action could select path in
// repoKey; with an empty repoKey, whether any enabled worker of action
// exists.
func (d *Downloads) Wants(action, repoKey, path string) bool {
	if repoKey == "" {
		return d.Index.Has(action)
	}
	return d.Index.Wants(action, repoKey, path)
}

// After encodes req's payload and queues its runs in the background. A
// failure is a WARN line naming the action and the repository, never the
// caller's: an after-action is best effort until it is queued, and
// durable after.
func (d *Downloads) After(ctx context.Context, req artapi.AfterRequest) {
	raw, err := d.encode(req)
	if err != nil {
		d.log().WarnContext(ctx, "after-action not queued", "action", req.Action, "repo", req.RepoKey,
			"path", req.Path, "error_code", model.CodePayloadTooLarge, "error", err)
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		d.log().WarnContext(ctx, "after-action not queued: the server is stopping",
			"action", req.Action, "repo", req.RepoKey, "path", req.Path)
		return
	}
	// The request may end, and its context be cancelled, before the queue
	// is written. Its values stay: the caller's principal is the runs'
	// triggeredBy (Dispatch).
	bg := context.WithoutCancel(ctx)
	d.pending.Go(func() {
		if err := d.Dispatch.Dispatch(bg, req.Action, req.RepoKey, string(req.Class), req.Path, raw); err != nil {
			d.log().WarnContext(bg, "after-action not queued", "action", req.Action, "repo", req.RepoKey,
				"path", req.Path, "error", err)
		}
	})
}

// Close waits for the queue writes After started; later calls queue
// nothing. The module calls it before the store closes.
func (d *Downloads) Close() {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
	d.pending.Wait()
}

// encode is req's payload as JSON within the limit: a download's headers
// are dropped, the largest first, until it fits [I] (JFrog documents the
// limit, not what an oversized input loses). A payload that fits the
// queue but not Limit is queued anyway, and its run records
// WORKER_PAYLOAD_TOO_LARGE; one the queue cannot hold is an error.
func (d *Downloads) encode(req artapi.AfterRequest) (json.RawMessage, error) {
	raw, err := json.Marshal(req.Payload)
	if err != nil {
		return nil, fmt.Errorf("encode the %s payload: %w", req.Action, err)
	}
	limit := int64(MaxDispatchPayload)
	if d.Limit > 0 {
		limit = min(limit, d.Limit)
	}
	if int64(len(raw)) <= limit {
		return raw, nil
	}
	p, ok := req.Payload.(artapi.AfterDownloadPayload)
	if ok {
		raw, err = trimHeaders(p, limit)
		if err != nil {
			return nil, fmt.Errorf("encode the %s payload: %w", req.Action, err)
		}
	}
	if len(raw) > MaxDispatchPayload {
		return nil, fmt.Errorf("the %s payload is %d bytes, over %d: %w", req.Action, len(raw), MaxDispatchPayload,
			errPayloadTooLarge)
	}
	return raw, nil
}

// trimHeaders encodes p without its largest headers, one at a time, until
// it fits limit or holds none.
func trimHeaders(p artapi.AfterDownloadPayload, limit int64) (json.RawMessage, error) {
	h := p.Headers
	if p.RequestHeaders != nil {
		h = p.RequestHeaders
	}
	h = maps.Clone(h)
	size := func(name string) int {
		n := len(name)
		for _, v := range h[name].Value {
			n += len(v)
		}
		return n
	}
	names := slices.SortedFunc(maps.Keys(h), func(a, b string) int {
		return cmp.Or(cmp.Compare(size(b), size(a)), cmp.Compare(a, b))
	})
	for {
		if p.RequestHeaders != nil {
			p.RequestHeaders = h
		} else {
			p.Headers = h
		}
		raw, err := json.Marshal(p)
		if err != nil || int64(len(raw)) <= limit || len(names) == 0 {
			return raw, err //nolint:wrapcheck // encode names the action
		}
		delete(h, names[0])
		names = names[1:]
	}
}
