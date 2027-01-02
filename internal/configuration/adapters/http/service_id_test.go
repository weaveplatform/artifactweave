package configurationhttp

import (
	"errors"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// TestAccServiceIDWithoutIdentity: a store with no instance identity is a
// server fault, never an empty id a client would build a scope from.
func TestAccServiceIDWithoutIdentity(t *testing.T) {
	_, err := SystemAPI{deps: Deps{Store: inmem.New()}}.
		GetServiceId(t.Context(), artgen.GetServiceIdRequestObject{})
	var e *apierror.Error
	if !errors.As(err, &e) || e.Status != http.StatusInternalServerError {
		t.Fatalf("err %v, want a 500", err)
	}
	if _, err := (SystemAPI{}).GetServiceId(t.Context(), artgen.GetServiceIdRequestObject{}); !errors.Is(err, apierror.ErrNotImplemented) {
		t.Fatalf("without a store: %v, want a 501", err)
	}
}
