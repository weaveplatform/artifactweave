package app

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
)

// releaseBundleDirs creates the release bundle import and export
// directories when absent (RB-07). An import directory that cannot be
// created or listed refuses start naming distribution.import_dir: every
// import would otherwise fail with a confinement error that never names
// the cause.
func releaseBundleDirs(cfg config.Config) error {
	imports := cfg.DistributionImportDir()
	if err := os.MkdirAll(imports, 0o700); err != nil {
		return fmt.Errorf("distribution.import_dir %s: %w", imports, err)
	}
	d, err := os.Open(imports)
	if err == nil {
		_, err = d.Readdirnames(1)
		_ = d.Close()
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("distribution.import_dir %s is not readable: %w", imports, err)
	}
	exports := cfg.DistributionExportDir()
	if err := os.MkdirAll(exports, 0o700); err != nil {
		return fmt.Errorf("release bundle export directory %s: %w", exports, err)
	}
	return nil
}

// releaseBundleDirsAndKeyring prepares the release bundle directories, then
// reads the keyring: both refuse start before the store is opened, so
// nothing needs closing when either fails.
func releaseBundleDirsAndKeyring(cfg config.Config) (*crypt.Keyring, error) {
	if err := releaseBundleDirs(cfg); err != nil {
		return nil, err
	}
	return Keyring(cfg)
}
