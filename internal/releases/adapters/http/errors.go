package releaseshttp

import (
	"context"
	"errors"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// apiError maps a releases error to the answer a client gets. The router
// renders it in the envelope its path selects, so a /distribution request
// gets the Distribution envelope and an /artifactory request the
// Artifactory one from the same value. kernel.ErrForbidden,
// ErrBadCredentials and ErrUnauthenticated are already typed and keep
// their status; an untyped error is a server fault whose cause only the
// access log sees.
func apiError(ctx context.Context, err error) error {
	var typed *apierror.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &typed):
		return err
	case errors.Is(err, kernel.ErrNotFound):
		return apierror.New(http.StatusNotFound, "Not found")
	case errors.Is(err, kernel.ErrConflict):
		return apierror.New(http.StatusConflict, "Conflict")
	case errors.Is(err, kernel.ErrInvalid):
		return apierror.New(http.StatusBadRequest, err.Error())
	default:
		httpkit.NoteCause(ctx, err)
		return apierror.New(http.StatusInternalServerError, "internal error")
	}
}

// adminOnly refuses a caller who is not an administrator before anything is
// read: 401 without a user, 403 for one who is not an administrator.
func adminOnly(ctx context.Context) error {
	if _, err := kernel.RequireAdmin(ctx); err != nil {
		return err //nolint:wrapcheck // the typed refusal carries its status
	}
	return nil
}
