//go:build !windows

package sandbox

import (
	"fmt"
	"os"
)

type poolConfinement struct{}

func (*poolConfinement) startConfined(exe string, args []string, attr *os.ProcAttr, coverage string) (*os.Process, error) {
	return startConfined(exe, args, attr, coverage)
}

func (*poolConfinement) close() error { return nil }

func (*poolConfinement) tempRoot() (string, error) {
	dir, err := os.MkdirTemp("", "artifactweave-worker-host-")
	if err != nil {
		return "", fmt.Errorf("create pool-private directory: %w", err)
	}
	return dir, nil
}
