package host

import (
	"errors"
	"strings"
	"time"

	"github.com/dop251/goja"

	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
)

// logCap bounds the bytes of log messages one execution keeps. Entries past
// it are dropped and one truncatedMessage entry marks the cut [I].
const logCap = 100 << 10

// truncatedMessage marks where an execution's logs were cut [I].
const truncatedMessage = "log truncated"

// consoleLevels are the console methods a worker has; each records its own
// name as the entry's level.
var consoleLevels = []string{"log", "info", "warn", "error", "debug"}

// newConsole builds the console object, whose methods append to the
// execution's logs.
func (x *execution) newConsole() *goja.Object {
	c := x.vm.NewObject()
	for _, level := range consoleLevels {
		// Set cannot fail on a fresh ordinary object.
		_ = c.Set(level, func(call goja.FunctionCall) goja.Value {
			x.logs.add(level, x.format(call.Arguments))
			return goja.Undefined()
		})
	}
	return c
}

// format joins console arguments with spaces as console.log does: strings
// as they are, Errors and functions by their string form, other objects as
// JSON, and anything JSON cannot represent by its string form.
func (x *execution) format(args []goja.Value) string {
	parts := make([]string, len(args))
	for i, a := range args {
		parts[i] = x.formatOne(a)
	}
	return strings.Join(parts, " ")
}

func (x *execution) formatOne(v goja.Value) string {
	obj, ok := v.(*goja.Object)
	if !ok {
		return v.String()
	}
	if _, fn := goja.AssertFunction(obj); fn || obj.ClassName() == "Error" {
		return obj.String()
	}
	s, err := x.stringify(goja.Undefined(), obj)
	if err != nil {
		var exc *goja.Exception
		if !errors.As(err, &exc) {
			// An interrupt or stack overflow: rethrown so the script stops.
			panic(err)
		}
		// A cyclic or BigInt-holding object: JSON cannot represent it.
		return obj.String()
	}
	if goja.IsUndefined(s) {
		return obj.String()
	}
	return s.String()
}

// logBook is one execution's console output, capped at logCap bytes of
// messages.
type logBook struct {
	entries   []sandbox.LogEntry
	size      int
	truncated bool
}

func (l *logBook) add(level, message string) {
	if l.truncated {
		return
	}
	entry := sandbox.LogEntry{Level: level, Message: message, Time: time.Now().UTC()}
	if l.size+len(message) > logCap {
		l.truncated = true
		entry.Level, entry.Message = "warn", truncatedMessage
	}
	l.size += len(message)
	l.entries = append(l.entries, entry)
}
