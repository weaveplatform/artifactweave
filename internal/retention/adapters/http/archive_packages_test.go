package retentionhttp

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// TestUnitRestoreAnswersInitializedMessage pins the 7.x restore answer
// (RESTORE_OPERATION_INITIALIZED_SUCCESSFULLY), which the legacy restore
// answered as "Restore process started" before #2231.
func TestUnitRestoreAnswersInitializedMessage(t *testing.T) {
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	s := ArchiveRestoreAPI{Legacy: func(context.Context, model.RestoreRequest) (model.ArchiveExecution, error) {
		return model.ArchiveExecution{ID: 41}, nil
	}}
	reply := storekit.Get[artgen.RestoreFromArchiveResponseObject](t)(s.RestoreFromArchive(ctx, artgen.RestoreFromArchiveRequestObject{
		Body: &artgen.RestoreFromArchiveJSONRequestBody{RestoreType: "ARTIFACT_RESTORE", ItemsToRestore: []string{"a/b"}},
	}))
	accepted, ok := reply.(artgen.RestoreFromArchive202JSONResponse)
	if !ok || accepted.Response == nil || *accepted.Response != "Restore process was initialized successfully." {
		t.Fatalf("legacy restore answer %+v", reply)
	}
}

func TestUnitRestoreArchivedPackagesAdmitsSmartRestore(t *testing.T) {
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "lead"})
	var got struct {
		project string
		req     model.RestoreRequest
	}
	s := ArchiveRestoreAPI{Smart: func(_ context.Context, project string, req model.RestoreRequest) (model.ArchiveExecution, error) {
		got.project, got.req = project, req
		if len(req.ManifestPaths) == 0 {
			return model.ArchiveExecution{}, model.ErrInvalidRestore
		}
		return model.ArchiveExecution{ID: 9}, nil
	}}
	body := &artgen.RestoreArchivedPackagesJSONRequestBody{
		ManifestPaths: []string{"a-1.0-1.json"}, RestoreToOriginal: new(true), FallbackDestinationPath: new("warm/sub"),
	}
	reply := storekit.Get[artgen.RestoreArchivedPackagesResponseObject](t)(s.RestoreArchivedPackages(ctx, artgen.RestoreArchivedPackagesRequestObject{
		Params: artgen.RestoreArchivedPackagesParams{ProjectKey: new("team")}, Body: body,
	}))
	storekit.Same[artgen.RestoreArchivedPackagesResponseObject](t, "answer", artgen.RestoreArchivedPackages200JSONResponse{
		ResponseMessage: "Restore process was initialized successfully.", RunSummaryId: 9,
	}, reply)
	storekit.Same(t, "request", model.RestoreRequest{
		Type: model.RestorePackage, ManifestPaths: body.ManifestPaths, ToOriginal: true, FallbackPath: "warm/sub",
	}, got.req)
	storekit.Same(t, "project", "team", got.project)
	_, err := s.RestoreArchivedPackages(ctx, artgen.RestoreArchivedPackagesRequestObject{Body: &artgen.RestoreArchivedPackagesJSONRequestBody{}})
	requireRestoreHTTPError(t, err, http.StatusBadRequest)
	_, err = s.RestoreArchivedPackages(ctx, artgen.RestoreArchivedPackagesRequestObject{})
	requireRestoreHTTPError(t, err, http.StatusBadRequest)
	_, err = ArchiveRestoreAPI{}.RestoreArchivedPackages(ctx, artgen.RestoreArchivedPackagesRequestObject{Body: body})
	requireRestoreHTTPError(t, err, http.StatusServiceUnavailable)
	_, err = s.RestoreArchivedPackages(t.Context(), artgen.RestoreArchivedPackagesRequestObject{Body: body})
	storekit.WantErr(t, err, kernel.ErrUnauthenticated)
}

func TestUnitSearchPackageArchivesAnswersOnePage(t *testing.T) {
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	var query artapi.ArchivedPackageQuery
	s := ArchiveRestoreAPI{Search: func(_ context.Context, project string, q artapi.ArchivedPackageQuery) ([]artapi.ArchivedPackageVersion, error) {
		query = q
		switch project {
		case "refused":
			return nil, &artapi.ArchivedPackageQueryError{Message: "Package type cannot be blank"}
		case "broken":
			return nil, errors.New("private store fault")
		}
		return []artapi.ArchivedPackageVersion{{
			ManifestName: "widget-1.0-5000.json", PackageType: "npm", Name: "@team/widget", Version: "1.0",
			Repository: "libs", ArchiveTime: time.UnixMilli(5000),
		}}, nil
	}}
	body := &artgen.SearchPackageArchivesJSONRequestBody{PackageType: "npm", Version: new("1.*"), ArchiveTimeFrom: new(int64(1))}
	reply := storekit.Get[artgen.SearchPackageArchivesResponseObject](t)(s.SearchPackageArchives(ctx, artgen.SearchPackageArchivesRequestObject{Body: body}))
	want := artgen.SearchPackageArchives200JSONResponse{Results: []artgen.ArchivePackageSearchResult{{
		ManifestName: "widget-1.0-5000.json", PackageType: "npm", PackageName: "@team/widget", Version: "1.0",
		OriginalRepository: "libs", ArchivingTime: 5000,
	}}}
	want.Range.EndPos, want.Range.Total = 1, 1
	storekit.Same[artgen.SearchPackageArchivesResponseObject](t, "answer", want, reply)
	storekit.Same(t, "query", artapi.ArchivedPackageQuery{PackageType: "npm", Version: body.Version, TimeFrom: body.ArchiveTimeFrom}, query)
	refused, err := s.SearchPackageArchives(ctx, artgen.SearchPackageArchivesRequestObject{
		Params: artgen.SearchPackageArchivesParams{ProjectKey: new("refused")}, Body: body,
	})
	if refused != nil {
		t.Fatalf("refused search answered %v", refused)
	}
	status := requireRestoreHTTPError(t, err, http.StatusBadRequest)
	storekit.Same(t, "validation message alone", "Package type cannot be blank", status.Message)
	_, err = s.SearchPackageArchives(ctx, artgen.SearchPackageArchivesRequestObject{
		Params: artgen.SearchPackageArchivesParams{ProjectKey: new("broken")}, Body: body,
	})
	requireRestoreHTTPError(t, err, http.StatusInternalServerError)
	_, err = s.SearchPackageArchives(ctx, artgen.SearchPackageArchivesRequestObject{})
	requireRestoreHTTPError(t, err, http.StatusBadRequest)
	_, err = ArchiveRestoreAPI{}.SearchPackageArchives(ctx, artgen.SearchPackageArchivesRequestObject{Body: body})
	requireRestoreHTTPError(t, err, http.StatusInternalServerError)
	_, err = s.SearchPackageArchives(t.Context(), artgen.SearchPackageArchivesRequestObject{Body: body})
	storekit.WantErr(t, err, kernel.ErrUnauthenticated)
}
