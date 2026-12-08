package acceptance

import (
	"time"

	"github.com/cucumber/godog"
)

// registerWaits adds the steps that wait for background work, such as
// Maven's maxUniqueSnapshots cleanup, which runs on a timer, the
// metadata the work queue writes after a deploy commits, and the effects
// of the workers that run after it.
func (w *world) registerWaits(sc *godog.ScenarioContext) {
	sc.Step(`^within (\d+) seconds GET "([^"]*)" as admin answers (\d+)$`, w.eventuallyStatus)
	sc.Step(
		`^within (\d+) seconds the JSON field "([^"]*)" of GET "([^"]*)" as admin has (\d+) entries$`,
		w.eventuallyLen,
	)
	sc.Step(
		`^within (\d+) seconds the body of GET "([^"]*)" as admin contains "([^"]*)"$`,
		w.eventuallyContains,
	)
	sc.Step(
		`^within (\d+) seconds the body of GET "([^"]*)" as admin does not contain "([^"]*)"$`,
		w.eventuallyLacks,
	)
	sc.Step(`^within (\d+) seconds jf "([^"]*)" succeeds with output containing "([^"]*)"$`, w.eventuallyJF)
}

// eventuallyJF reruns a jf command until it succeeds with output
// containing want, or seconds have gone, for an effect the server applies
// after it answered, such as a property an AFTER_CREATE worker sets.
func (w *world) eventuallyJF(seconds int, args, want string) error {
	deadline := time.Now().Add(time.Duration(seconds) * time.Second)
	for {
		err := w.runJF(args)
		if err == nil {
			err = w.commandSucceeds()
		}
		if err == nil {
			err = w.outputContains(want)
		}
		if err == nil || time.Now().After(deadline) {
			return err
		}
		time.Sleep(time.Second)
	}
}

// eventually retries check, each time after a fresh GET of path as admin,
// until it passes or seconds have gone, and returns its last error.
func (w *world) eventually(seconds int, path string, check func() error) error {
	deadline := time.Now().Add(time.Duration(seconds) * time.Second)
	for {
		err := w.getAsAdmin(path)
		if err == nil {
			err = check()
		}
		if err == nil || time.Now().After(deadline) {
			return err
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (w *world) eventuallyStatus(seconds int, path string, want int) error {
	return w.eventually(seconds, path, func() error { return w.statusIs(want) })
}

func (w *world) eventuallyLen(seconds int, key, path string, want int) error {
	return w.eventually(seconds, path, func() error { return w.jsonFieldLen(key, want) })
}

func (w *world) eventuallyContains(seconds int, path, want string) error {
	return w.eventually(seconds, path, func() error { return w.bodyContains(want) })
}

func (w *world) eventuallyLacks(seconds int, path, unwanted string) error {
	return w.eventually(seconds, path, func() error { return w.outputLacks(unwanted) })
}
