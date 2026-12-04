package retentionhttp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
)

func TestUnitArchivePreviewRequiresPlatformAdmin(t *testing.T) {
	for name, tc := range map[string]struct {
		ctx  context.Context
		want error
	}{
		"unauthenticated": {t.Context(), kernel.ErrUnauthenticated},
		"user":            {kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "user"}), kernel.ErrForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			var api ArchivePreviewAPI
			if _, err := api.ConvertSearchCriteriaToAql(tc.ctx, artgen.ConvertSearchCriteriaToAqlRequestObject{}); !errors.Is(err, tc.want) {
				t.Errorf("convert authorization = %v; want %v", err, tc.want)
			}
			if _, err := api.PreviewArchivePolicyByModel(tc.ctx, artgen.PreviewArchivePolicyByModelRequestObject{}); !errors.Is(err, tc.want) {
				t.Errorf("preview authorization = %v; want %v", err, tc.want)
			}
		})
	}
}

func TestUnitArchivePreviewWireAndAdmissionFailures(t *testing.T) {
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	body := artgen.PreviewArchivePolicyByModelJSONRequestBody{AqlQuery: new("items.find({})")}
	modelRequest := artgen.PreviewArchivePolicyByModelRequestObject{Body: &body}
	api := ArchivePreviewAPI{}
	_, err := api.ConvertSearchCriteriaToAql(ctx, artgen.ConvertSearchCriteriaToAqlRequestObject{})
	checkArchivePreviewError(t, err, http.StatusBadRequest, 0)
	_, err = api.ConvertSearchCriteriaToAql(ctx, artgen.ConvertSearchCriteriaToAqlRequestObject{Body: new(artgen.ConvertSearchCriteriaToAqlTextRequestBody("[]"))})
	checkArchivePreviewError(t, err, http.StatusBadRequest, 0)
	converted, err := api.ConvertSearchCriteriaToAql(ctx, artgen.ConvertSearchCriteriaToAqlRequestObject{
		Body: new(artgen.ConvertSearchCriteriaToAqlTextRequestBody(`{}`)),
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	if err := converted.VisitConvertSearchCriteriaToAqlResponse(rec); err != nil ||
		rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), `"items.find(`) {
		t.Fatalf("conversion HTTP response: %d %s, %v", rec.Code, rec.Body, err)
	}
	_, err = api.PreviewArchivePolicyByModel(ctx, artgen.PreviewArchivePolicyByModelRequestObject{})
	checkArchivePreviewError(t, err, http.StatusBadRequest, 0)
	_, err = api.PreviewArchivePolicyByModel(ctx, modelRequest)
	checkArchivePreviewError(t, err, http.StatusServiceUnavailable, 1)

	api.Selector = &archive.Selector{Tx: inmem.New(), Items: func(_ context.Context, q artifactsapi.ArchiveItemQuery) ([]artifactsapi.ArchiveItem, error) {
		if q.AQL != *body.AqlQuery {
			t.Fatalf("unexpected query: %s", q.AQL)
		}
		return []artifactsapi.ArchiveItem{{ID: 1, Size: 15}}, nil
	}}
	preview, err := api.PreviewArchivePolicyByModel(ctx, modelRequest)
	if err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	if err := preview.VisitPreviewArchivePolicyByModelResponse(rec); err != nil ||
		rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"count":1,"totalSize":15}` {
		t.Fatalf("preview HTTP response: %d %s, %v", rec.Code, rec.Body, err)
	}

	raw := httpkit.WithRawBody(ctx, []byte(`{"searchCriteriaForm":{"foreign":true}}`))
	_, err = api.PreviewArchivePolicyByModel(raw, modelRequest)
	checkArchivePreviewError(t, err, http.StatusBadRequest, 0)
}

func TestUnitArchivePreviewMapsEstimateErrors(t *testing.T) {
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	q := artgen.PreviewArchivePolicyByModelJSONRequestBody{AqlQuery: new("items.find({})")}
	for _, tc := range []struct {
		err           error
		status, retry int
	}{
		{kernel.ErrConflict, http.StatusServiceUnavailable, 1},
		{kernel.ErrStore, http.StatusInternalServerError, 0},
	} {
		api := ArchivePreviewAPI{Selector: &archive.Selector{
			Tx: inmem.New(),
			Items: func(context.Context, artifactsapi.ArchiveItemQuery) ([]artifactsapi.ArchiveItem, error) {
				return nil, tc.err
			},
		}}
		_, err := api.PreviewArchivePolicyByModel(ctx, artgen.PreviewArchivePolicyByModelRequestObject{Body: &q})
		checkArchivePreviewError(t, err, tc.status, tc.retry)
	}
}

func checkArchivePreviewError(t *testing.T, err error, status, retry int) {
	t.Helper()
	var wire *apierror.Error
	if !errors.As(err, &wire) || wire.Status != status || wire.RetryAfterSeconds != retry {
		t.Fatalf("preview error %v; want status %d and retry %d", err, status, retry)
	}
}

func TestUnitArchivePreviewRetainsOnlyTheUnsavedModelBody(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		want         bool
	}{
		{http.MethodPost, archiveModelPreviewPath, true},
		{http.MethodGet, archiveModelPreviewPath, false},
		{http.MethodPost, "/artifactory/api/retention/archive/policies/convertToAql", false},
		{http.MethodPost, "/artifactory/api/retention/archive/policies/nightly/preview", false},
	} {
		r := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, nil)
		if got := KeepsArchivePreviewBody(r); got != tc.want {
			t.Errorf("%s %s: retains body = %v; want %v", tc.method, tc.path, got, tc.want)
		}
	}
}

func TestUnitArchivePreviewInvalidDirectRequestEncodingReturnsInternalError(t *testing.T) {
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	req := artgen.PreviewArchivePolicyByModelRequestObject{
		Body: &artgen.PreviewArchivePolicyByModelJSONRequestBody{
			SearchCriteriaForm: &artgen.ArchiveSearchCriteriaForm{
				AdditionalProperties: map[string]any{"cannot_encode": make(chan int)},
			},
		},
	}
	_, err := (ArchivePreviewAPI{}).PreviewArchivePolicyByModel(ctx, req)
	checkArchivePreviewError(t, err, http.StatusInternalServerError, 0)
}
