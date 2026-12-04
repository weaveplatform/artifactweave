package retentionhttp

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

func TestUnitArchiveNamespaceAuthorizesBeforeLookup(t *testing.T) {
	for _, tc := range []struct {
		name      string
		principal kernel.Principal
		status    int
	}{
		{"anonymous", kernel.Principal{Anonymous: true}, http.StatusUnauthorized},
		{"user", kernel.Principal{Name: "user"}, http.StatusForbidden},
		{"admin", kernel.Principal{Name: "admin", Admin: true}, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := kernel.WithPrincipal(t.Context(), tc.principal)
			calls := 0
			s := ArchiveAPI{NamespaceID: func(context.Context) (string, error) {
				calls++
				return "namespace", nil
			}}
			out, err := s.GetNamespace(ctx, artgen.GetNamespaceRequestObject{})
			if tc.status == http.StatusOK {
				got, ok := out.(artgen.GetNamespace200JSONResponse)
				if err != nil || calls != 1 || !ok || got.JfrogColdStorageNamespaceId == nil || *got.JfrogColdStorageNamespaceId != "namespace" {
					t.Fatalf("namespace response = %v, %v; lookup calls = %d", out, err, calls)
				}
				return
			}
			var refusal *apierror.Error
			if out != nil || calls != 0 || !errors.As(err, &refusal) || refusal.Status != tc.status {
				t.Fatalf("refusal response = %v, %v; lookup calls = %d", out, err, calls)
			}
		})
	}
}
