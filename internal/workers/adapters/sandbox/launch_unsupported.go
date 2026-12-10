//go:build !windows && !darwin && (!linux || (!amd64 && !arm64))

package sandbox

import (
	"errors"
	"os"
	"runtime"
)

func startConfined(string, []string, *os.ProcAttr, string) (*os.Process, error) {
	return nil, errors.New("worker-host confinement is unavailable on " + runtime.GOOS + "/" + runtime.GOARCH)
}
