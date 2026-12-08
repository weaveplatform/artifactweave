package acceptance

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"github.com/cucumber/godog"

	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
)

// registerWorkers adds the steps the jf worker scenarios need: a directory
// to scaffold into, since `jf worker init` writes into the directory it
// runs in; a registry on a chosen database, since a saved worker's
// definition, secrets, properties and history are written to its SQL
// tables, optionally with the history on; and a request as a user who is
// not an administrator, for a shared worker.
func (w *world) registerWorkers(sc *godog.ScenarioContext) {
	sc.Step(`^an empty directory "([^"]*)"$`, w.emptyDirectory)
	sc.Step(`^the registry is running on "(sqlite|postgres)"$`, w.startOn)
	sc.Step(`^the registry is running on "(sqlite|postgres)" with the workers history$`, w.startOnWithHistory)
	sc.Step(`^I (POST|PUT) "([^"]*)" as "([^"]*)" with password "([^"]*)" with body:$`, w.sendAs)
}

// startOnWithHistory starts the registry on backend with the execution
// history enabled, which is off by default as in 7.x.
func (w *world) startOnWithHistory(backend string) error {
	w.env = append(w.env, "ARTIFACTWEAVE_WORKERS_HISTORY_ENABLED=true")
	return w.startOn(backend)
}

// sendAs sends a body as a user other than admin: a signed-in user who
// may run only shared workers.
func (w *world) sendAs(method, path, user, password string, body *godog.DocString) error {
	return w.send(method, w.expand(path), w.expand(body.Content), func(r *http.Request) {
		r.SetBasicAuth(user, password)
	})
}

// emptyDirectory creates name among the scenario's files.
func (w *world) emptyDirectory(name string) error {
	dir, err := w.filesDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dir, name), 0o750); err != nil {
		return fmt.Errorf("create %s: %w", name, err)
	}
	return nil
}

// startOn starts the registry on backend: SQLite in its data directory, or
// a scratch database of the PostgreSQL container sqltest runs. It stops a
// registry a feature's Background started first, so a scenario of a
// feature that starts one for every scenario can run on both databases
// without leaving the first process running.
func (w *world) startOn(backend string) error {
	w.stop()
	w.env = append(w.env, "ARTIFACTWEAVE_DATABASE_DRIVER="+backend, "ARTIFACTWEAVE_DATABASE_DSN=")
	if backend == "postgres" {
		dsn := sqltest.ScratchDSN(w.t, sqltest.PostgresDSN(w.t))
		w.env = append(w.env, "ARTIFACTWEAVE_DATABASE_DSN="+dsn)
	}
	return w.start()
}
