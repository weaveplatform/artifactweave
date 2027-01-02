package work

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Defaults for Options left zero.
const (
	DefaultWorkers     = 4
	DefaultLease       = 2 * time.Minute
	DefaultMaxAttempts = 10
	DefaultPoll        = time.Second
	// maxBackoff caps the wait between retries.
	maxBackoff = 10 * time.Minute
	// settle bounds each attempt at the store calls that end a run, which
	// must happen even when the run's own context has been cancelled. It also
	// bounds all the attempts of a run that a reader waits for (EnsureFresh),
	// which has its answer already.
	settle = 10 * time.Second
	// maxSettle bounds all the attempts of a worker's run, within its lease, and
	// of a pass that hands back what it held. A store that is down refuses the
	// other workers' leases too, so a waiting worker costs little then; the
	// bound is for a record that the store refuses for one item only, which at
	// the default lease would otherwise hold a worker for good.
	maxSettle = time.Minute
	// settleWait is the wait after the first failed attempt; it doubles up to
	// maxSettleWait.
	settleWait    = 100 * time.Millisecond
	maxSettleWait = 5 * time.Second
)

var (
	// ErrPermanent marks a refusal that cannot succeed through automatic retries.
	// The failed operation remains parked and visible until explicitly enqueued.
	ErrPermanent = errors.New("work: permanent refusal")
	// ErrParked reports that the work a reader waits for keeps failing and
	// is parked until it is enqueued again.
	ErrParked = errors.New("work: parked")
	// ErrNoHandler reports a kind with no registered handler.
	ErrNoHandler = errors.New("work: no handler")
	// ErrOptions reports options New cannot use.
	ErrOptions = errors.New("work: invalid options")
	// ErrDuplicateHandler reports a second handler for one kind.
	ErrDuplicateHandler = errors.New("work: kind already has a handler")
	// ErrPanic reports a handler that panicked.
	ErrPanic = errors.New("work: handler panicked")
	// ErrUnsettled retains retryable work when its owner could not durably
	// publish a final business outcome. It does not bypass backoff or leases.
	ErrUnsettled = errors.New("work: durable outcome is not settled")
)

// Handler does the work of one item. It must be idempotent: an item can run
// more than once, for example when a worker stops after the work but before
// recording it. A cancelled ctx means the queue is stopping or the lease was
// lost; the handler should return promptly.
type Handler func(ctx context.Context, item WorkItem) error

// Options configures a Queue.
type Options struct {
	// Workers is how many items run at once on this node.
	Workers int
	// Lease is how long a run holds its item before another worker may
	// take it over; a running item's lease is extended every half lease.
	Lease time.Duration
	// MaxAttempts is how many runs an item gets before it is parked.
	MaxAttempts int
	// Poll is how long an idle worker waits before asking again, when no
	// enqueue on this node wakes it sooner.
	Poll time.Duration
	// Holder names this node's leases; empty uses the host name, the
	// process id and a random suffix.
	Holder string
	// Backoff is the wait before an item's next run after its attempt'th
	// failed; nil doubles from a second up to ten minutes.
	Backoff func(attempt int) time.Duration
	Now     func() time.Time
	Log     *slog.Logger
	// Meters exports the queue's metrics (decision 0016); nil exports none.
	Meters metric.MeterProvider
}

// Store is what the queue needs from persistence: the queue table, and a
// hook that runs fn once the caller's transaction commits (Enqueue wakes the
// workers through it).
type Store interface {
	WorkQueue() WorkQueue
	AfterCommit(ctx context.Context, fn func())
}

// Queue runs the persistent work queue for one node.
type Queue struct {
	st       Store
	q        WorkQueue
	o        Options
	mu       sync.Mutex
	handlers map[string]Handler
	// every is the interval of each periodic kind (HandleEvery).
	every   map[string]time.Duration
	wake    chan struct{}
	running atomic.Int64
	runs    metric.Int64Counter
}

// New returns a queue over st; register handlers with Handle before Run.
func New(st Store, o Options) (*Queue, error) {
	if o.Workers == 0 {
		o.Workers = DefaultWorkers
	}
	if o.Lease == 0 {
		o.Lease = DefaultLease
	}
	if o.MaxAttempts == 0 {
		o.MaxAttempts = DefaultMaxAttempts
	}
	if o.Poll == 0 {
		o.Poll = DefaultPoll
	}
	if o.Workers < 0 || o.Lease < 0 || o.MaxAttempts < 0 || o.Poll < 0 {
		return nil, fmt.Errorf(
			"%w: workers, lease, attempts and poll must not be negative",
			ErrOptions,
		)
	}
	if o.Holder == "" {
		o.Holder = holderName()
	}
	if o.Backoff == nil {
		o.Backoff = Backoff
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Meters == nil {
		o.Meters = noop.NewMeterProvider()
	}
	q := &Queue{
		st: st, q: st.WorkQueue(), o: o,
		handlers: map[string]Handler{}, every: map[string]time.Duration{},
		wake: make(chan struct{}, 1),
	}
	if err := q.instrument(); err != nil {
		return nil, err
	}
	return q, nil
}

// Backoff doubles from one second after the first failure up to ten
// minutes.
func Backoff(attempt int) time.Duration {
	d := time.Second
	for i := 1; i < attempt && d < maxBackoff; i++ {
		d *= 2
	}
	return min(d, maxBackoff)
}

func holderName() string {
	host, _ := os.Hostname()
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%s/%d/%s", host, os.Getpid(), hex.EncodeToString(b))
}

// Handle registers h for kind. Register every handler before Run: Run
// leases only the kinds registered when it starts. A second handler for one
// kind is an error.
func (q *Queue) Handle(kind string, h Handler) error {
	return q.handle(kind, 0, h)
}

// HandleEvery registers h for kind as periodic work, for work that
// Artifactory does on a timer rather than as it is asked for, such as its
// snapshot cleanup every five minutes. An item of kind is not run as soon
// as it is due: it waits in the queue, so a restart keeps it, for the next
// tick of a timer every interval on each node, which runs every item of
// kind then due (RunDue). EnsureFresh still runs one at once. Register it
// before Run, as Handle.
func (q *Queue) HandleEvery(kind string, every time.Duration, h Handler) error {
	if every <= 0 {
		return fmt.Errorf("%w: periodic kind %q needs an interval above zero", ErrOptions, kind)
	}
	return q.handle(kind, every, h)
}

func (q *Queue) handle(kind string, every time.Duration, h Handler) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, dup := q.handlers[kind]; dup {
		return fmt.Errorf("%w: %q", ErrDuplicateHandler, kind)
	}
	q.handlers[kind] = h
	if every > 0 {
		q.every[kind] = every
	}
	return nil
}

func (q *Queue) handler(kind string) (Handler, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	h, ok := q.handlers[kind]
	return h, ok
}

// schedule splits the registered kinds into those the workers lease as
// they fall due and the periodic ones, with their intervals.
func (q *Queue) schedule() (polled []string, periodic map[string]time.Duration) {
	q.mu.Lock()
	defer q.mu.Unlock()
	periodic = maps.Clone(q.every)
	for k := range q.handlers {
		if _, ok := periodic[k]; !ok {
			polled = append(polled, k)
		}
	}
	slices.Sort(polled)
	return polled, periodic
}

// Enqueue asks for kind's work on key. Call it with the context of the
// transaction that makes the change needing the work, so the work is asked
// for exactly when the change commits; this node's workers are woken once
// it has.
func (q *Queue) Enqueue(ctx context.Context, kind, key string, payload []byte) error {
	if err := q.q.Enqueue(ctx, kind, key, payload, q.o.Now()); err != nil {
		return fmt.Errorf("work: enqueue %s/%s: %w", kind, key, err)
	}
	q.st.AfterCommit(ctx, q.signal)
	return nil
}

// EnqueueNow requests a fresh run without a pending retry's backoff, as
// operator replay and a token key rotation need. An active lease is
// retained and marked dirty, so a stale worker cannot settle a newer run.
// The store does it in one write (WorkQueue.EnqueueNow), so it succeeds
// outside a transaction too, when another node takes and completes the
// item at once.
func (q *Queue) EnqueueNow(ctx context.Context, kind, key string, payload []byte) error {
	if err := q.q.EnqueueNow(ctx, kind, key, payload, q.o.Now()); err != nil {
		return fmt.Errorf("work: enqueue now %s/%s: %w", kind, key, err)
	}
	q.st.AfterCommit(ctx, q.signal)
	return nil
}

// EnqueueAhead is Enqueue for work that goes before the rest: a new item
// is due lead earlier than now, and Lease hands out the longest due
// first, so of the items due together it is taken ahead of any enqueued
// within lead after it. A pending item keeps its schedule, as Enqueue's
// does. Federation's prioritized repositories use it to dispatch ahead of
// standard ones.
func (q *Queue) EnqueueAhead(ctx context.Context, kind, key string, payload []byte, lead time.Duration) error {
	if err := q.q.Enqueue(ctx, kind, key, payload, q.o.Now().Add(-lead)); err != nil {
		return fmt.Errorf("work: enqueue %s/%s: %w", kind, key, err)
	}
	q.st.AfterCommit(ctx, q.signal)
	return nil
}

// signal wakes one idle worker, if any.
func (q *Queue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// Run leases and runs items until ctx ends, then hands back the leases of
// runs it cuts short and returns once every run has settled. Periodic
// kinds run on their own timers, outside the workers.
func (q *Queue) Run(ctx context.Context) error {
	polled, periodic := q.schedule()
	if len(polled) == 0 && len(periodic) == 0 {
		<-ctx.Done()
		return nil
	}
	var wg sync.WaitGroup
	if len(polled) > 0 {
		for range q.o.Workers {
			wg.Go(func() { q.worker(ctx, polled) })
		}
	}
	for kind, every := range periodic {
		wg.Go(func() { q.tick(ctx, kind, every) })
	}
	wg.Wait()
	return nil
}

// tick runs kind's due items every interval until ctx ends.
func (q *Queue) tick(ctx context.Context, kind string, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, err := q.RunDue(ctx, kind); err != nil && ctx.Err() == nil {
				q.o.Log.Warn("work queue periodic run failed", "kind", kind, "error", err)
			}
		}
	}
}

// RunDue runs every item of kind that is due now, one after another, and
// returns how many runs it made. A periodic kind's timer calls it; so may a
// caller that need not wait for the timer, such as a test. A run that fails
// is retried after its backoff, never in the same pass, and an item asked
// for again during its run waits for the next pass.
func (q *Queue) RunDue(ctx context.Context, kind string) (int, error) {
	if _, ok := q.handler(kind); !ok {
		return 0, fmt.Errorf("%w for %q", ErrNoHandler, kind)
	}
	ran := map[string]bool{}
	held := map[string]WorkItem{}
	err := q.pass(ctx, kind, ran, held)
	return len(ran), errors.Join(err, q.handBack(ctx, held))
}

// pass leases and runs kind's due items until none is left. An item met
// again after its run is kept leased in held, so the next lease passes over
// it. Handing it back at once is not enough: due again from now, it can tie
// with an item not yet run on a clock as coarse as Windows', and the lease
// order then hands it out again ahead of that item (#576). Its lease is not
// extended: should a long pass outlast it, another node may run the item,
// or this pass meet it again and hold it anew.
func (q *Queue) pass(ctx context.Context, kind string, ran map[string]bool,
	held map[string]WorkItem,
) error {
	kinds := []string{kind}
	for ctx.Err() == nil {
		now := q.o.Now()
		items, err := q.q.Lease(ctx, WorkLease{
			Kinds: kinds, Holder: q.o.Holder, Limit: 1, Until: now.Add(q.o.Lease), Now: now,
		})
		switch {
		case err != nil:
			return fmt.Errorf("work: lease %s: %w", kind, err)
		case len(items) == 0:
			return nil
		}
		it := items[0]
		if ran[it.Key] {
			held[it.Key] = it
			continue
		}
		ran[it.Key] = true
		_ = q.run(ctx, it, maxSettle)
	}
	return nil
}

// handBack releases the items a pass held, unrun, so their attempts are not
// counted and the next pass takes them. It runs even when the pass was
// cancelled, as settle does, or they would wait out their leases.
//
// While the store fails it tries again as record does, but item by item in
// rounds, so one that the store refuses does not use up the time of the rest.
// All the rounds share one bound. Once ctx has ended, settle is left for all
// the items together and no further round follows the one under way or, in a
// wait, the next.
func (q *Queue) handBack(ctx context.Context, held map[string]WorkItem) error {
	bound, cancel := context.WithTimeout(context.WithoutCancel(ctx), maxSettle)
	defer cancel()
	defer context.AfterFunc(ctx, func() { time.AfterFunc(settle, cancel) })()
	left := slices.Sorted(maps.Keys(held))
	failed := map[string]error{}
	wait := settleWait
	for repeat := false; ; repeat = true {
		left = slices.DeleteFunc(left, func(key string) bool {
			it := held[key]
			if repeat && !q.o.Now().Before(it.LeaseUntil) {
				return true
			}
			err := q.recordOnce(bound, it, repeat, func(ctx context.Context, now time.Time) error {
				return q.q.Release(ctx, it.Kind, it.Key, it.Generation, now)
			})
			// ErrConflict: its lease ran out and another node took it over.
			if err == nil || errors.Is(err, kernel.ErrConflict) {
				delete(failed, key)
				return true
			}
			failed[key] = fmt.Errorf("work: release %s/%s: %w", it.Kind, it.Key, err)
			return false
		})
		if len(left) == 0 || ctx.Err() != nil || !pause(ctx, bound, wait) {
			break
		}
		wait = min(wait*2, maxSettleWait)
	}
	errs := make([]error, 0, len(failed))
	for _, key := range slices.Sorted(maps.Keys(failed)) {
		errs = append(errs, failed[key])
	}
	return errors.Join(errs...)
}

func (q *Queue) worker(ctx context.Context, kinds []string) {
	for ctx.Err() == nil {
		now := q.o.Now()
		items, err := q.q.Lease(ctx, WorkLease{
			Kinds: kinds, Holder: q.o.Holder, Limit: 1, Until: now.Add(q.o.Lease), Now: now,
		})
		if err != nil {
			if ctx.Err() == nil {
				q.o.Log.Warn("work queue lease failed", "error", err)
			}
			q.idle(ctx)
			continue
		}
		if len(items) == 0 {
			q.idle(ctx)
			continue
		}
		// More may be due: let another idle worker look too.
		q.signal()
		_ = q.run(ctx, items[0], maxSettle)
	}
}

// idle waits for a wake-up, the poll interval or the end of ctx.
func (q *Queue) idle(ctx context.Context) {
	t := time.NewTimer(q.o.Poll)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-q.wake:
	case <-t.C:
	}
}

// run runs a leased item's handler and records how it ended, trying for at
// most limit to record it. It returns the handler's error.
func (q *Queue) run(ctx context.Context, it WorkItem, limit time.Duration) error {
	q.running.Add(1)
	defer q.running.Add(-1)
	h, ok := q.handler(it.Kind)
	if !ok {
		// Only registered kinds are leased; a reader's LeaseKey of another
		// kind is refused before it gets here.
		return fmt.Errorf("%w for %q", ErrNoHandler, it.Kind)
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	beat := make(chan time.Time, 1)
	go q.heartbeat(runCtx, cancel, it, beat)
	it.FinalAttempt = it.Attempts >= q.o.MaxAttempts
	err := call(runCtx, h, it)
	cancel()
	q.settle(ctx, it, err, <-beat, limit)
	return err
}

// heartbeat extends a run's lease every half lease until the run ends, and
// cancels the run when the lease is lost. It then sends done the end of the
// lease as far as it knows it, the zero time for a lost one.
func (q *Queue) heartbeat(
	ctx context.Context,
	cancel context.CancelFunc,
	it WorkItem,
	done chan<- time.Time,
) {
	until := it.LeaseUntil
	defer func() { done <- until }()
	t := time.NewTicker(q.o.Lease / 2)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			now := q.o.Now()
			next := now.Add(q.o.Lease)
			err := q.q.Extend(ctx, it.Kind, it.Key, it.Generation, next, now)
			if err == nil {
				until = next
			}
			if errors.Is(err, kernel.ErrConflict) {
				until = time.Time{}
				q.o.Log.Warn("work queue lease lost", "kind", it.Kind, "key", it.Key)
				cancel()
				return
			}
			if err != nil && ctx.Err() == nil {
				q.o.Log.Warn("work queue lease extension failed", "kind", it.Kind, "error", err)
			}
		}
	}
}

// call runs h, turning a panic into an error so one bad item cannot stop a
// worker.
func call(ctx context.Context, h Handler, it WorkItem) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v\n%s", ErrPanic, r, debug.Stack())
		}
	}()
	return h(ctx, it)
}

// settle records how a run ended: done, retried, parked, or handed back when
// the queue is stopping. lease is the last known end of the run's lease, and
// limit the longest that settle may go on trying to record (record).
func (q *Queue) settle(ctx context.Context, it WorkItem, runErr error, lease time.Time, limit time.Duration) {
	var (
		outcome string
		write   func(ctx context.Context, now time.Time) error
	)
	// The failures are logged here and not with the write, so each is logged
	// once per run, and before a store that is down delays its record.
	switch {
	case runErr == nil:
		outcome = "completed"
		write = func(ctx context.Context, now time.Time) error {
			return q.q.Complete(ctx, it.Kind, it.Key, it.Generation, now)
		}
	case ctx.Err() != nil:
		outcome = "released"
		write = func(ctx context.Context, now time.Time) error {
			return q.q.Release(ctx, it.Kind, it.Key, it.Generation, now)
		}
	default:
		park := !errors.Is(runErr, ErrUnsettled) &&
			(it.Attempts >= q.o.MaxAttempts || errors.Is(runErr, ErrPermanent))
		if park {
			outcome = "parked"
			q.o.Log.Error("work item parked",
				"kind", it.Kind, "key", it.Key, "attempts", it.Attempts, "error", runErr)
		} else {
			outcome = "failed"
			q.o.Log.Warn("work item failed; retrying",
				"kind", it.Kind, "key", it.Key, "attempt", it.Attempts, "error", runErr)
		}
		// The wait before the next run counts from the end of this one. Counted
		// from the attempt that records it, a slow store would be added to it.
		retryAt := q.o.Now().Add(q.o.Backoff(it.Attempts))
		write = func(ctx context.Context, now time.Time) error {
			return q.q.Fail(ctx, it.Kind, it.Key, it.Generation, WorkFailure{
				Error: errorText(runErr), Park: park, RetryAt: retryAt, Now: now,
			})
		}
	}
	attempts, err := q.record(ctx, it, lease, limit, write)
	switch {
	case errors.Is(err, kernel.ErrConflict):
		// Another worker took the item over after this run's lease ran out;
		// its own run decides how the item ends. After a repeat it can also
		// mean that an earlier attempt was committed and its answer lost: the
		// item then stands as this run left it, and only the count says lost.
		outcome = "lost"
	case err != nil:
		q.o.Log.Warn("work queue could not record a run",
			"kind", it.Kind, "key", it.Key, "record_attempts", attempts, "error", err)
	}
	q.runs.Add(context.WithoutCancel(ctx), 1, metric.WithAttributes(
		metricKind(it.Kind), attribute.String("outcome", outcome)))
}

// errorText returns err's text as every store can keep it. PostgreSQL refuses
// a text value with a NUL or invalid UTF-8, which an error that quotes a
// remote's answer can hold; the failure could then never be recorded, and the
// item would run again at the end of each lease without backoff or parking.
func errorText(err error) string {
	const replacement = "\uFFFD"
	return strings.ReplaceAll(strings.ToValidUTF8(err.Error(), replacement), "\x00", replacement)
}

// record writes how a run ended, and writes it again after a short wait
// while the store fails: a record that is given up leaves the item leased to
// nobody, and no worker can run it until that lease ends. It returns how many
// attempts it made and the last one's error, kernel.ErrConflict when the run
// no longer holds the item.
//
// It gives up when limit has passed or the lease has run out, whichever is
// first. The lease is not extended to go on for longer: past its end any
// worker may run the item, so it no longer stands still. A later attempt could
// still spare it a second run, or give a failed one its backoff, but only if no
// worker has taken it by then, and that is not worth holding this one for. The
// time left is measured once and then waited out on a timer, so a clock that
// jumps or stands still cannot hold the worker.
//
// Once ctx has ended, which is how the queue stops, at most one more attempt
// starts and none follows a failed one. Run's callers wait for the workers
// without a limit of their own, so stopping takes up to one attempt's time,
// as it does for a run that settles first time.
func (q *Queue) record(
	ctx context.Context,
	it WorkItem,
	lease time.Time,
	limit time.Duration,
	write func(ctx context.Context, now time.Time) error,
) (int, error) {
	window := min(lease.Sub(q.o.Now()), limit)
	// The first attempt has its full time even when the lease is at its end:
	// the item is still this run's until another worker takes it.
	all, cancel := context.WithTimeout(context.WithoutCancel(ctx), max(window, settle))
	defer cancel()
	open, closed := context.WithTimeout(all, window)
	defer closed()
	wait := settleWait
	for attempt := 1; ; attempt++ {
		err := q.recordOnce(all, it, attempt > 1, write)
		if err == nil || errors.Is(err, kernel.ErrConflict) || ctx.Err() != nil {
			return attempt, err
		}
		if !pause(ctx, open, wait) {
			return attempt, err
		}
		wait = min(wait*2, maxSettleWait)
	}
}

// pause waits for d between two attempts, less when ctx ends first, and
// reports whether open still allows the next one.
func pause(ctx, open context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-open.Done():
	case <-ctx.Done():
	case <-t.C:
	}
	return open.Err() == nil
}

// recordOnce makes one attempt to record a run. The time it writes is its
// own, so that a late record is not stamped earlier than a change made to the
// item meanwhile.
//
// A repeat first looks whether the run still holds the item, since the
// generation alone does not prove it. An earlier attempt may have deleted the
// item without its answer arriving; work asked for since then is a new item,
// whose generations start again from one, and the repeat would end a run of
// that one. Enqueued tells the two apart.
func (q *Queue) recordOnce(
	ctx context.Context,
	it WorkItem,
	repeat bool,
	write func(ctx context.Context, now time.Time) error,
) error {
	ctx, cancel := context.WithTimeout(ctx, settle)
	defer cancel()
	if repeat {
		cur, err := q.q.Get(ctx, it.Kind, it.Key)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return fmt.Errorf("work: %s/%s is gone: %w", it.Kind, it.Key, kernel.ErrConflict)
		case err != nil:
			return fmt.Errorf("work: get %s/%s: %w", it.Kind, it.Key, err)
		case cur.State != WorkLeased || cur.Generation != it.Generation || !cur.Enqueued.Equal(it.Enqueued):
			return fmt.Errorf("work: %s/%s has another run: %w", it.Kind, it.Key, kernel.ErrConflict)
		}
	}
	return write(ctx, q.o.Now())
}

// EnsureFresh brings the work owed for kind and key up to date before the
// caller reads what it derives: it runs a waiting item now, in the caller's
// context, or waits for a run already in progress elsewhere. It returns nil
// when nothing is owed, the handler's error when the run it made fails, and
// ErrParked when the item is parked.
func (q *Queue) EnsureFresh(ctx context.Context, kind, key string) error {
	if _, ok := q.handler(kind); !ok {
		return fmt.Errorf("%w for %q", ErrNoHandler, kind)
	}
	// Most reads owe nothing, as every download of a Maven metadata file
	// asks: a plain read says so without the locking transaction a lease
	// takes, which on SQLite holds its one writer. Any other answer is left
	// to the lease.
	if _, err := q.q.Get(ctx, kind, key); errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	wait := 10 * time.Millisecond
	for {
		now := q.o.Now()
		it, took, err := q.q.LeaseKey(ctx, kind, key, WorkLease{
			Holder: q.o.Holder, Until: now.Add(q.o.Lease), Now: now,
		})
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return nil
		case err != nil:
			return fmt.Errorf("work: ensure %s/%s: %w", kind, key, err)
		case took:
			return q.run(ctx, it, settle)
		case it.State == WorkParked:
			return fmt.Errorf("%w: %s/%s: %s", ErrParked, kind, key, it.LastError)
		}
		// Running elsewhere: wait for that run to end.
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return fmt.Errorf("work: ensure %s/%s: %w", kind, key, ctx.Err())
		case <-t.C:
		}
		wait = min(wait*2, q.o.Poll)
	}
}

// WaitIdle returns once no item of a registered kind is pending or leased
// and no run is in progress on this node, for tests. Parked items do not
// count; an item that keeps failing keeps it waiting until ctx ends. A
// pending item of a periodic kind does not count either, since it waits
// for its timer by design; RunDue runs it.
func (q *Queue) WaitIdle(ctx context.Context) error {
	polled, periodic := q.schedule()
	for {
		busy := q.running.Load() > 0
		if !busy {
			stats, err := q.q.Stats(ctx)
			if err != nil {
				return fmt.Errorf("work: wait idle: %w", err)
			}
			for _, st := range stats {
				_, timed := periodic[st.Kind]
				switch {
				case slices.Contains(polled, st.Kind) && st.Pending+st.Leased > 0,
					timed && st.Leased > 0:
					busy = true
				}
			}
		}
		if !busy {
			return nil
		}
		t := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			return fmt.Errorf("work: wait idle: %w", ctx.Err())
		case <-t.C:
		}
	}
}

// meterName is the queue's OpenTelemetry instrumentation scope, this
// package's import path. P9d set it once, to this path, so dashboards and
// alert rules that select on the scope changed once (decision 0044).
const meterName = "github.com/weaveplatform/artifactweave/internal/platform/work"

// Percent must also be escaped so a literal "%2F" remains distinct from a slash.
var escapeMetricKind = strings.NewReplacer("%", "%25", "/", "%2F")

func metricKind(kind string) attribute.KeyValue {
	return attribute.String("kind", escapeMetricKind.Replace(kind))
}

// instrument registers the queue's metrics: items by kind and state, the
// age of the oldest pending item, and runs by outcome. Kinds are code
// constants, so the labels stay bounded (decision 0016).
func (q *Queue) instrument() error {
	m := q.o.Meters.Meter(meterName)
	var err error
	if q.runs, err = m.Int64Counter("artifactweave.work.runs",
		metric.WithDescription("Work queue runs, by kind and outcome"),
		metric.WithUnit("{run}")); err != nil {
		return fmt.Errorf("work: metrics: %w", err)
	}
	items, err := m.Int64ObservableGauge("artifactweave.work.items",
		metric.WithDescription("Work queue items, by kind and state"),
		metric.WithUnit("{item}"))
	if err != nil {
		return fmt.Errorf("work: metrics: %w", err)
	}
	oldest, err := m.Float64ObservableGauge("artifactweave.work.oldest_pending",
		metric.WithDescription("Age of the oldest pending work item, by kind"),
		metric.WithUnit("s"))
	if err != nil {
		return fmt.Errorf("work: metrics: %w", err)
	}
	_, err = m.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		stats, err := q.q.Stats(ctx)
		if err != nil {
			return fmt.Errorf("work: metrics: %w", err)
		}
		now := q.o.Now()
		for _, st := range stats {
			kind := metricKind(st.Kind)
			for state, n := range map[WorkState]int64{
				WorkPending: st.Pending, WorkLeased: st.Leased, WorkParked: st.Parked,
			} {
				o.ObserveInt64(
					items,
					n,
					metric.WithAttributes(kind, attribute.String("state", string(state))),
				)
			}
			age := 0.0
			if !st.OldestPending.IsZero() {
				age = now.Sub(st.OldestPending).Seconds()
			}
			o.ObserveFloat64(oldest, age, metric.WithAttributes(kind))
		}
		return nil
	}, items, oldest)
	if err != nil {
		return fmt.Errorf("work: metrics: %w", err)
	}
	return nil
}
