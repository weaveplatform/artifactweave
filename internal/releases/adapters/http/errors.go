package releaseshttp

import (
	"context"
	"errors"
	"net/http"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/retention"
)

// apiError maps a releases error to the answer a client gets. The router
// renders it in the envelope its path selects, so a /distribution request
// gets the Distribution envelope and an /artifactory request the
// Artifactory one from the same value. kernel.ErrForbidden,
// ErrBadCredentials and ErrUnauthenticated are already typed and keep
// their status; an untyped error is a server fault whose cause only the
// access log sees.
func apiError(ctx context.Context, err error) error {
	var timeout *httpkit.BodyTimeoutError
	var typed *apierror.Error
	var refusal *accessapi.TokenRefusal
	switch {
	case err == nil:
		return nil
	case errors.As(err, &typed), errors.As(err, &timeout):
		return err
	case errors.As(err, &refusal):
		// A token worker's refusal (HOOK-08), its message in the
		// Distribution envelope.
		return apierror.New(http.StatusForbidden, refusal.Message)
	case errors.Is(err, retention.ErrDisabled):
		// JFrog answers retention's keep, report, delete and audit with 405
		// while the service is disabled.
		return apierror.New(http.StatusMethodNotAllowed, "Release bundle retention is disabled")
	case errors.Is(err, bundlev1.ErrKept):
		return apierror.New(http.StatusForbidden, err.Error())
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
