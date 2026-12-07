package acceptance

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/cucumber/godog"
)

// registerWorkers adds the step `jf worker init` needs: a directory to
// scaffold into, since it writes into the directory it runs in.
func (w *world) registerWorkers(sc *godog.ScenarioContext) {
	sc.Step(`^an empty directory "([^"]*)"$`, w.emptyDirectory)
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
