package scim

import (
	"context"
	"errors"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// fail maps an error to the one a SCIM operation answers. An authentication
// or authorization error and an *apierror.Error keep their status, and the
// latter its scimType: the core refuses with those. A missing resource is a
// 404 that names only what the caller asked for. Anything else is logged and
// answered as a 500 that names nothing internal.
func (a *ProvisioningAPI) fail(ctx context.Context, op, notFound string, err error) error {
	var ae *apierror.Error
	switch {
	case errors.As(err, &ae), errors.Is(err, kernel.ErrUnauthenticated),
		errors.Is(err, kernel.ErrForbidden), errors.Is(err, kernel.ErrAPIRestricted):
		return err
	case errors.Is(err, kernel.ErrNotFound):
		return apierror.New(http.StatusNotFound, notFound)
	default:
		a.log().ErrorContext(ctx, op, "request_id", httpkit.RequestIDFrom(ctx), "error", err)
		return apierror.New(http.StatusInternalServerError, "internal error")
	}
}
