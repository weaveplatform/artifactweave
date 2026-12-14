package execute

import (
	"context"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/weaveplatform/artifactweave/internal/workers/core/catalogue"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// MeterName is shared by the worker engine, gate and definition sampler.
const MeterName = "github.com/weaveplatform/artifactweave/internal/workers"

type recorder struct {
	executions, skipped metric.Int64Counter
	duration, queued    metric.Float64Histogram
	cpu                 metric.Float64Counter

	completed, succeeded, failed metric.Int64Counter
	processing                   metric.Int64UpDownCounter
	totalCPU, totalTime          metric.Float64Counter

	mu   sync.Mutex
	peak map[string]int64
	// Forget also invalidates writers admitted before the delete committed.
	active map[*execution]string
}

// Instrument names and units are constants. A registration error is a programming error.
func mustInstrument[T any](instrument T, err error) T {
	if err != nil {
		panic(err)
	}
	return instrument
}

func newRecorder(provider metric.MeterProvider) *recorder {
	if _, disabled := provider.(noop.MeterProvider); provider == nil || disabled {
		return nil
	}
	m := provider.Meter(MeterName)
	histogram := func(name, help string) metric.Float64Histogram {
		return mustInstrument(m.Float64Histogram(name, metric.WithDescription(help), metric.WithUnit("s"),
			metric.WithExplicitBucketBoundaries(0.005, 0.025, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 300)))
	}
	counter := func(name, help string) metric.Int64Counter {
		return mustInstrument(m.Int64Counter(name, metric.WithDescription(help)))
	}
	r := &recorder{
		executions: counter("artifactweave.workers.executions", "Worker executions by trigger and outcome"),
		skipped:    counter("artifactweave.workers.skipped", "Workers skipped before admission"),
		duration:   histogram("artifactweave.workers.execution.duration", "Worker execution time on a helper"),
		queued:     histogram("artifactweave.workers.execution.queued", "Time waiting for a worker helper"),
		cpu:        mustInstrument(m.Float64Counter("artifactweave.workers.execution.cpu", metric.WithDescription("Worker CPU time"), metric.WithUnit("s"))),
		completed:  counter("jfwks_execution_count_count", "Completed worker executions"),
		succeeded:  counter("jfwks_execution_success_count", "Successful worker executions"),
		failed:     counter("jfwks_execution_failure_count", "Failed worker executions"),
		processing: mustInstrument(m.Int64UpDownCounter("jfwks_execution_processing_count", metric.WithDescription("Worker executions in progress"))),
		totalCPU:   mustInstrument(m.Float64Counter("jfwks_execution_cpu_time_count", metric.WithUnit("ms"), metric.WithDescription("Total worker CPU time in milliseconds"))),
		totalTime:  mustInstrument(m.Float64Counter("jfwks_execution_time_count", metric.WithUnit("ms"), metric.WithDescription("Total worker execution time in milliseconds"))),
		peak:       make(map[string]int64),
		active:     make(map[*execution]string),
	}
	mustInstrument(m.Int64ObservableGauge("artifactweave.workers.execution.peak_heap",
		metric.WithUnit("By"), metric.WithDescription("Peak heap of the last worker execution"),
		metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			for worker, bytes := range r.peak {
				o.Observe(bytes, metric.WithAttributes(attribute.String("worker", worker)))
			}
			return nil
		})))
	return r
}

func savedKey(key string) string {
	if strings.HasPrefix(key, "_") {
		return "_" + key
	}
	return key
}

func (x *execution) workerLabel() string {
	if x.opts.Unsaved || x.w.Key == "" {
		return "_unsaved"
	}
	return savedKey(x.w.Key)
}

// Forget drops the last-run gauge after a saved definition is deleted.
// Cumulative histograms and counters keep their history until restart.
func (e *Engine) Forget(key string) {
	r := e.metrics
	if r == nil {
		return
	}
	label := savedKey(key)
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.peak, label)
	for x, worker := range r.active {
		if worker == label {
			delete(r.active, x)
		}
	}
}

func actionLabel(action model.WorkerAction) attribute.KeyValue {
	name, ok := catalogue.Canonical(string(action))
	if !ok {
		name = "other"
	}
	return attribute.String("action", name)
}

func (x *execution) isTest() bool { return x.opts.TestRun || x.trigger == model.TriggerTest }

func (x *execution) triggerLabel() string {
	if x.isTest() {
		return string(model.TriggerTest)
	}
	switch x.trigger {
	case model.TriggerEvent, model.TriggerHTTP, model.TriggerRerun, model.TriggerScheduled:
		return string(x.trigger)
	default:
		return "other"
	}
}

func executionOutcome(code string) string {
	switch code {
	case "":
		return "success"
	case model.CodeMemoryLimit, model.CodeCPULimit, model.CodeExecutionTimeout, model.CodeQueueTimeout,
		model.CodeKilled, model.CodeFloatingPromise, model.CodeScriptError, model.CodePayloadTooLarge:
		return strings.ToLower(strings.TrimPrefix(code, "WORKER_"))
	default:
		return "other"
	}
}

func (r *recorder) skip(ctx context.Context, action model.WorkerAction, reason string) {
	if r != nil {
		r.skipped.Add(ctx, 1, metric.WithAttributes(actionLabel(action), attribute.String("reason", reason)))
	}
}

func (r *recorder) begin(ctx context.Context, x *execution) {
	r.mu.Lock()
	r.active[x] = x.workerLabel()
	r.mu.Unlock()
	if !x.isTest() {
		r.processing.Add(ctx, 1)
	}
}

func (r *recorder) end(ctx context.Context, x *execution) {
	if !x.isTest() {
		r.processing.Add(ctx, -1)
	}
	r.dropWriter(x)
}

func (r *recorder) dropWriter(x *execution) {
	r.mu.Lock()
	delete(r.active, x)
	r.mu.Unlock()
}

func (r *recorder) count(ctx context.Context, x *execution, outcome string) {
	r.executions.Add(ctx, 1, metric.WithAttributes(attribute.String("worker", x.workerLabel()), actionLabel(x.w.Action),
		attribute.String("trigger", x.triggerLabel()), attribute.String("outcome", outcome)))
}

func (r *recorder) record(ctx context.Context, x *execution, out model.RunOutput) {
	r.count(ctx, x, executionOutcome(out.ErrorCode))
	worker := attribute.String("worker", x.workerLabel())
	attrs := metric.WithAttributes(worker)
	r.duration.Record(ctx, out.Ran.Seconds(), metric.WithAttributes(worker, actionLabel(x.w.Action)))
	r.queued.Record(ctx, out.Queued.Seconds(), attrs)
	r.cpu.Add(ctx, out.CPU.Seconds(), attrs)
	r.mu.Lock()
	if key, ok := r.active[x]; ok {
		r.peak[key] = out.PeakHeap
	}
	r.mu.Unlock()
	if x.isTest() {
		return
	}
	// Research 41 section 7 assigns only aggregates, with fractional milliseconds.
	r.completed.Add(ctx, 1)
	r.totalTime.Add(ctx, float64(out.Ran)/float64(time.Millisecond))
	r.totalCPU.Add(ctx, float64(out.CPU)/float64(time.Millisecond))
	if out.ErrorCode == "" {
		r.succeeded.Add(ctx, 1)
	} else {
		r.failed.Add(ctx, 1)
	}
}
