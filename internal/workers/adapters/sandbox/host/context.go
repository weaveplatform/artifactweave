package host

import (
	"encoding/json"
	"errors"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/dop251/goja"

	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
)

// newContext builds the script's context object: JFrog's PlatformContext
// (baseUrl, platformToken, clients, wait, state, getRemainingExecutionTime,
// crypto, secrets and properties), then each member in the helper's
// options. Every network call is a Call frame the server answers: the
// helper has no network capability of its own.
func (x *execution) newContext() (*goja.Object, error) {
	c := x.vm.NewObject()
	x.staged = make(map[string]string, len(x.run.Context.State))
	maps.Copy(x.staged, x.run.Context.State)
	members := map[string]any{
		"baseUrl":                   x.run.Context.BaseURL,
		"wait":                      x.wait,
		"getRemainingExecutionTime": x.remainingTime,
		"clients":                   x.newClients(),
		"state":                     x.newState(),
		"crypto":                    x.newCrypto(),
		"secrets":                   x.object(map[string]any{"get": x.secret}),
		"properties":                x.object(map[string]any{"get": x.property}),
	}
	for _, name := range slices.Sorted(maps.Keys(members)) {
		if err := c.Set(name, members[name]); err != nil {
			return nil, err //nolint:wrapcheck // goja's text is the script error
		}
	}
	// A getter, so the token is issued only when the script reads it.
	err := c.DefineAccessorProperty("platformToken", x.vm.ToValue(x.platformToken), nil, goja.FLAG_FALSE, goja.FLAG_TRUE)
	if err != nil {
		return nil, err //nolint:wrapcheck // goja's text is the script error
	}
	for _, m := range x.h.opts.members {
		if err := m(x, c); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// wait returns a promise that resolves after the given milliseconds; when
// the deadline comes first, the deadline fails the execution instead. It is
// the only timer a worker has.
func (x *execution) wait(call goja.FunctionCall) goja.Value {
	ms := min(max(call.Argument(0).ToInteger(), 0), math.MaxInt64/int64(time.Millisecond))
	d := time.Duration(ms) * time.Millisecond
	p, settle := x.promise(true)
	fire := func() { settle(func() (goja.Value, error) { return goja.Undefined(), nil }) }
	if left := max(time.Until(x.deadline), 0); !x.deadline.IsZero() && left <= d {
		// Settling at the deadline would race the deadline's own timer,
		// and a script that won would return instead of failing (#2290).
		d, fire = left, func() { x.breach(sandbox.BreachTime) }
	}
	x.timers = append(x.timers, afterFunc(d, fire))
	return x.vm.ToValue(p)
}

// remainingTime is getRemainingExecutionTime: whole milliseconds to the
// deadline, never negative; Infinity for a Run without one.
func (x *execution) remainingTime(goja.FunctionCall) goja.Value {
	if x.deadline.IsZero() {
		return x.vm.ToValue(math.Inf(1))
	}
	return x.vm.ToValue(max(time.Until(x.deadline), 0).Milliseconds())
}

// promise returns a new promise and the function that settles it. settle
// may be called once, from any goroutine: it queues a job that runs produce
// on the loop and resolves the promise with its value, or rejects it with an
// Error carrying produce's error text. A counted promise is a host operation
// the script must await before its own promise settles, or the execution
// fails with WORKER_FLOATING_PROMISE; RT-04's *AndForget calls are not
// counted.
func (x *execution) promise(counted bool) (*goja.Promise, func(produce func() (goja.Value, error))) {
	p, resolve, reject := x.vm.NewPromise()
	if counted {
		x.pending++
	}
	settle := func(produce func() (goja.Value, error)) {
		x.post(func() error {
			if counted {
				x.pending--
			}
			v, err := produce()
			var rj *rejection
			if errors.As(err, &rj) {
				return reject(rj.value)
			}
			if err != nil {
				e, nerr := x.vm.New(x.errorCtor, x.vm.ToValue(err.Error()))
				if nerr != nil {
					return nerr //nolint:wrapcheck // classified by failure
				}
				return reject(e)
			}
			return resolve(v)
		})
	}
	return p, settle
}

// callAsync sends a Call frame for service.method with args and returns a
// promise its Reply settles: with the reply's value parsed from JSON, or
// rejected with an Error carrying the reply's error. Arguments JSON cannot
// represent throw, as JSON.stringify would.
func (x *execution) callAsync(service, method string, args []goja.Value, counted bool) goja.Value {
	return x.callAsyncWith(service, method, args, counted, x.fromReply)
}

// callAsyncWith is callAsync with its own conversion of the Reply, run on
// the loop; a *rejection it returns rejects the promise with its value.
func (x *execution) callAsyncWith(
	service, method string, args []goja.Value, counted bool, convert func(*sandbox.Reply) (goja.Value, error),
) goja.Value {
	id, err := x.sendCall(service, method, args)
	if err != nil {
		x.throw(err)
	}
	p, settle := x.promise(counted)
	x.calls[id] = func(r *sandbox.Reply) {
		settle(func() (goja.Value, error) { return convert(r) })
	}
	return x.vm.ToValue(p)
}

// rejection rejects a promise with a script value, such as an axios error
// carrying its response, rather than an Error with a text.
type rejection struct{ value goja.Value }

func (r *rejection) Error() string { return r.value.String() }

// callSync sends a Call frame and holds the loop until its Reply, for a
// synchronous member such as a property getter. The wait counts toward the
// running call's timeout and the deadline: when either passes, it returns
// and the pending interrupt stops the script. Replies to asynchronous calls
// that arrive meanwhile are queued for the loop. It throws the reply's error
// into the script.
func (x *execution) callSync(service, method string, args []goja.Value) goja.Value {
	id, err := x.sendCall(service, method, args)
	if err != nil {
		x.throw(err)
	}
	for {
		select {
		case f := <-x.h.frames:
			r := x.dispatch(f, id)
			if r == nil {
				continue
			}
			v, err := x.fromReply(r)
			if err != nil {
				x.throw(err)
			}
			return v
		case <-x.wake:
			return goja.Undefined()
		}
	}
}

// sendCall writes a Call frame with args as a JSON array and returns its
// call ID.
func (x *execution) sendCall(service, method string, args []goja.Value) (uint64, error) {
	items := make([]any, len(args))
	for i, a := range args {
		items[i] = a
	}
	s, err := x.stringify(goja.Undefined(), x.vm.NewArray(items...))
	if err != nil {
		return 0, err //nolint:wrapcheck // goja's text is the script's error
	}
	// A watchdog can interrupt while this native call prepares its arguments.
	// Serialize its frame with breach so only the terminal result can follow.
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.kind != "" || x.stopped {
		return 0, errStopped
	}
	x.nextCall++
	id := x.nextCall
	err = x.h.out.write(sandbox.Call{
		ExecutionID: x.run.ExecutionID,
		CallID:      id,
		Service:     service,
		Method:      method,
		Args:        json.RawMessage(s.String()),
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

// fromReply returns a Reply's value parsed from JSON, or its error.
func (x *execution) fromReply(r *sandbox.Reply) (goja.Value, error) {
	if r.Error != "" {
		return nil, errors.New(r.Error) //nolint:err113 // the server's text for the script
	}
	if len(r.Value) == 0 {
		return goja.Undefined(), nil
	}
	return x.parse(goja.Undefined(), x.vm.ToValue(string(r.Value))) //nolint:wrapcheck // the script's error
}

// throw raises err in the script from a host function: a JavaScript
// exception or an uncatchable goja error as it is, any other error as an
// Error with its text.
func (x *execution) throw(err error) {
	var exc *goja.Exception
	if errors.As(err, &exc) {
		panic(exc.Value())
	}
	var interrupted *goja.InterruptedError
	var overflow *goja.StackOverflowError
	if errors.As(err, &interrupted) || errors.As(err, &overflow) {
		panic(err)
	}
	e, nerr := x.vm.New(x.errorCtor, x.vm.ToValue(err.Error()))
	if nerr != nil {
		panic(nerr)
	}
	panic(e)
}
