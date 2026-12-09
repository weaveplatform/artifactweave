package afteraction

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/events"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/workers/core/catalogue"
	"github.com/weaveplatform/artifactweave/internal/workers/core/execute"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// Consumer is the durable event consumer of every event-driven
// after-action. Its name is part of its stored position: renaming it
// would start a new consumer at the stream's retained head.
const Consumer = "workers.after-actions"

// Kind is the work kind of one after-action run, shared by the event
// consumer and Dispatch.
const Kind = "workers.run-after"

// MaxDispatchPayload is the largest payload Dispatch queues: half the work
// queue's limit, since the item wraps the payload and the queue refuses
// the whole item over work.MaxWorkPayload.
const MaxDispatchPayload = work.MaxWorkPayload / 2

// Subscriber is the event bus (events.Bus).
type Subscriber interface {
	Subscribe(topic, consumer string, handler events.Handler) error
}

// Queue enqueues work inside the caller's transaction (work.Queue).
type Queue interface {
	Enqueue(ctx context.Context, kind, key string, payload []byte) error
}

// Repositories reads a repository's configuration, for its class
// (artifacts/api.Repositories).
type Repositories interface {
	Get(ctx context.Context, key string) (repo.Config, error)
}

// Properties reads a stored item's properties, in a remote repository's
// cache when cached is set (artifacts/api.PropertyReader):
// kernel.ErrNotFound when it is gone.
type Properties interface {
	Properties(ctx context.Context, repoKey string, cached bool, path string) (map[string][]string, error)
}

// Builds reads a published run's build-info document and the repository
// that stores it (artifacts/api.BuildDocuments): kernel.ErrNotFound when
// the run is gone.
type Builds interface {
	Document(ctx context.Context, projectKey, name, number string, started time.Time) ([]byte, string, error)
}

// Engine is the execution engine (execute.Engine): the cheap pre-check of
// which enabled workers want an artifact, and the run.
type Engine interface {
	Wants(ctx context.Context, action model.WorkerAction, repoKey string, class repo.Class, itemPath string) ([]model.Worker, error)
	Run(ctx context.Context, w model.Worker, t model.WorkerTrigger, payload json.RawMessage,
		opts execute.RunOptions) (model.Outcome, error)
}

// Item is the payload of one Kind work item: self-contained, so it
// survives the pruning of the event it came from (events.Handler).
type Item struct {
	Worker string `json:"worker"`
	// Action is the canonical action the worker was enqueued for; a
	// worker whose action has changed since is not run.
	Action string `json:"action"`
	// Topic and Event are the event an event trigger queued, the payload
	// as committed; Data is Dispatch's prepared input instead.
	Topic   string          `json:"topic,omitempty"`
	Event   json.RawMessage `json:"event,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
	RepoKey string          `json:"repo_key"`
	Class   repo.Class      `json:"class"`
	Path    string          `json:"path"`
	// Owner is the repository's project as the event recorded it
	// (execute.Target.Owner); empty for a platform repository and for
	// Dispatch, whose repository exists when it runs.
	Owner       string `json:"owner,omitempty"`
	TriggeredBy string `json:"triggered_by"`
	// At is when the event was committed, or Dispatch was called.
	At time.Time `json:"at"`
}

// Service queues after-action runs from committed events and Dispatch,
// and runs them from the work queue.
type Service struct {
	Store        port.Store
	Queue        Queue
	Repositories Repositories
	// Properties reads a landed item's properties when an AFTER_COPY or
	// AFTER_MOVE worker runs, and an item's values of a key when an
	// AFTER_PROPERTY_CREATE worker runs; nil sends none.
	Properties Properties
	// Builds reads a published run's document when an
	// AFTER_BUILD_INFO_SAVE worker runs (artifacts/api.BuildDocuments);
	// nil sends no build.
	Builds Builds
	Engine Engine
	// BaseURL is base_url, from which servletContextUrl is built.
	BaseURL string
	// Now stamps Dispatch's items; time.Now when nil.
	Now func() time.Time
	// Log is artifactweave.workers; nil discards.
	Log *slog.Logger
}

func (s *Service) log() *slog.Logger {
	if s.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return s.Log
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Subscribe subscribes the Consumer to every topic an after-action has a
// producer for. internal/app calls it before the bus freezes its
// subscriptions.
func (s *Service) Subscribe(bus Subscriber) error {
	for _, name := range slices.Sorted(maps.Keys(topics)) {
		if err := bus.Subscribe(name, Consumer, s.consume); err != nil {
			return fmt.Errorf("subscribe %s to %s: %w", Consumer, name, err)
		}
	}
	return nil
}

// consume is the Consumer's handler. It runs inside the event's
// transaction and reads only the store, so it performs no network I/O
// (events.Handler): it lists the enabled workers of the topic's action
// whose filter selects the artifact and queues one item per worker, keyed
// by worker and delivery so that a redelivery re-queues the same key and
// two events never coalesce. With no matching worker the acknowledgement
// alone commits.
func (s *Service) consume(ctx context.Context, d events.Delivery) error {
	t, ok := topics[d.Event.Topic]
	if !ok {
		return nil
	}
	subj, ok, err := t.subject(d.Event.Payload)
	if err != nil {
		// A payload the producer committed and this consumer cannot read
		// never becomes readable: failing would park the whole stream.
		s.log().WarnContext(ctx, "after-action event unreadable; skipped",
			"topic", d.Event.Topic, "origin", d.Event.Origin, "seq", d.Event.Seq, "error", err)
		return nil
	}
	if !ok {
		return nil
	}
	class := subj.class
	if class == "" && !t.unscoped {
		var ok bool
		class, ok, err = s.class(ctx, subj.repoKey)
		if err != nil || !ok && !t.outlivesRepository {
			return err
		}
	}
	return s.enqueue(ctx, t.action, d.Key, subj.repoKey, class, subj.path, Item{
		Topic: d.Event.Topic, Event: d.Event.Payload, TriggeredBy: principal(subj.actor), At: d.Event.At,
		Owner: subj.owner,
	})
}

// class reads the repository's class; ok is false when the repository is
// gone, with the artifact the event concerns.
func (s *Service) class(ctx context.Context, key string) (repo.Class, bool, error) {
	c, err := s.Repositories.Get(ctx, key)
	if errors.Is(err, kernel.ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read repository %q: %w", key, err)
	}
	return c.Class, true, nil
}

// enqueue queues one item for each enabled worker of action whose filter
// selects the artifact, keyed <worker>/<suffix>.
func (s *Service) enqueue(
	ctx context.Context, action, suffix, repoKey string, class repo.Class, itemPath string, it Item,
) error {
	matched, err := s.Engine.Wants(ctx, model.WorkerAction(action), repoKey, class, itemPath)
	if err != nil {
		return fmt.Errorf("after-action workers of %s: %w", action, err)
	}
	it.Action, it.RepoKey, it.Class, it.Path = action, repoKey, class, itemPath
	for _, w := range matched {
		it.Worker = w.Key
		raw, err := json.Marshal(it)
		if err != nil {
			return fmt.Errorf("encode after-action item: %w", err)
		}
		if err := s.Queue.Enqueue(ctx, Kind, w.Key+"/"+suffix, raw); err != nil {
			return fmt.Errorf("queue worker %s for %s: %w", w.Key, action, err)
		}
	}
	return nil
}

// Dispatch queues action's matching workers for the artifact at itemPath
// in repoKey, with payload as their input, for producers that are not
// events (HOOK-09, HOOK-10). It joins the caller's transaction, so the
// items commit or roll back with the caller's change; without one it
// commits them at once. kernel.ErrInvalid for an action the catalogue
// does not know, or a payload the work queue cannot hold.
func (s *Service) Dispatch(ctx context.Context, action, repoKey, class, itemPath string, payload json.RawMessage) error {
	name, ok := catalogue.Canonical(action)
	if !ok {
		return fmt.Errorf("dispatch: unknown action %q: %w", action, kernel.ErrInvalid)
	}
	if len(payload) > MaxDispatchPayload {
		return fmt.Errorf("dispatch %s: payload of %d bytes: %w", name, len(payload), kernel.ErrInvalid)
	}
	it := Item{Data: payload, TriggeredBy: principal(outbox.ActorFrom(ctx, "")), At: s.now()}
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		// A random suffix: a direct dispatch has no delivery to key it by,
		// and two dispatches of one artifact are two runs.
		return s.enqueue(ctx, name, randomKey(), repoKey, repo.Class(class), itemPath, it)
	})
	if err != nil {
		return fmt.Errorf("dispatch %s: %w", name, err)
	}
	return nil
}

func randomKey() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Run is the Kind work handler. It runs outside any transaction, and the
// run holds none (baseline rule 13). It completes without running a worker
// that is gone, disabled or blocked, or whose action has changed since
// the item was queued [I], and the engine skips one whose filter no
// longer selects the artifact. A run that ends in a script failure or a
// limit is recorded and counted by the engine and completes: running a
// failing script again would only feed its back-off. Only an error the
// engine marks execute.ErrRetry (a store failure, WORKER_QUEUE_TIMEOUT, a
// pool closing), or one without an outcome, goes back to the queue, which
// retries it with its back-off and parks it after its attempts.
func (s *Service) Run(ctx context.Context, item work.WorkItem) error {
	var it Item
	if err := json.Unmarshal(item.Payload, &it); err != nil {
		return fmt.Errorf("decode after-action item %s: %w: %w", item.Key, err, work.ErrPermanent)
	}
	w, err := s.Store.Workers().Get(ctx, it.Worker)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read after-action worker %q: %w", it.Worker, err)
	}
	if !w.Enabled {
		return nil
	}
	if name, _ := catalogue.Canonical(string(w.Action)); name != it.Action {
		return nil
	}
	data := it.Data
	if it.Topic != "" {
		t, ok := topics[it.Topic]
		if !ok {
			return fmt.Errorf("after-action item %s: unknown topic %q: %w", item.Key, it.Topic, work.ErrPermanent)
		}
		data, err = t.request(ctx, s, it)
		if errors.Is(err, errTransient) {
			return fmt.Errorf("after-action item %s: %w", item.Key, err)
		}
		if err != nil {
			return fmt.Errorf("after-action item %s: %w: %w", item.Key, err, work.ErrPermanent)
		}
	}
	_, err = s.Engine.Run(ctx, w, model.TriggerEvent, data, execute.RunOptions{
		TriggeredBy: it.TriggeredBy,
		Target:      &execute.Target{RepoKey: it.RepoKey, Class: it.Class, Path: it.Path, Owner: it.Owner},
	})
	switch {
	case err == nil, errors.Is(err, execute.ErrNotRunnable):
		return nil
	case errors.Is(err, execute.ErrBlocked):
		s.log().InfoContext(ctx, "blocked worker's after-action skipped", "worker", w.Key, "error", err)
		return nil
	}
	return fmt.Errorf("run after-action worker %q: %w", w.Key, err)
}
