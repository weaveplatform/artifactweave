package acceptance

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/cucumber/godog"

	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
)

// registerWorkers adds the steps the jf worker scenarios need: a directory
// to scaffold into, since `jf worker init` writes into the directory it
// runs in, and a registry on a chosen database, since a saved worker's
// definition, secrets and properties are written to its SQL tables.
func (w *world) registerWorkers(sc *godog.ScenarioContext) {
	sc.Step(`^an empty directory "([^"]*)"$`, w.emptyDirectory)
	sc.Step(`^the registry is running on "(sqlite|postgres)"$`, w.startOn)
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
// a scratch database of the PostgreSQL container sqltest runs.
func (w *world) startOn(backend string) error {
	w.env = append(w.env, "ARTIFACTWEAVE_DATABASE_DRIVER="+backend, "ARTIFACTWEAVE_DATABASE_DSN=")
	if backend == "postgres" {
		dsn := sqltest.ScratchDSN(w.t, sqltest.PostgresDSN(w.t))
		w.env = append(w.env, "ARTIFACTWEAVE_DATABASE_DSN="+dsn)
	}
	return w.start()
}
