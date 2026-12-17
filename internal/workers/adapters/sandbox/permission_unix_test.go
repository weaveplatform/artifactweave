//go:build !windows

package sandbox_test

import (
	"errors"
	"io"
	"io/fs"
)

func networkPermissionDenied(err error) bool { return errors.Is(err, fs.ErrPermission) }

func logFixtureDiagnostics(io.Writer, string, string) {}
