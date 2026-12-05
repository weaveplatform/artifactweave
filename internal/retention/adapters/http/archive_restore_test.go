package retentionhttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/idempotency"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

func TestUnitArchiveRestoreRefusesUnavailableAdmission(t *testing.T) {
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	s := ArchiveRestoreAPI{}
	reply, err := s.RestoreFromArchive(ctx, artgen.RestoreFromArchiveRequestObject{})
	if reply != nil {
		t.Fatalf("missing request body returned an acceptance: %v", reply)
	}
	requireRestoreHTTPError(t, err, http.StatusBadRequest)
	reply, err = s.RestoreFromArchive(ctx, artgen.RestoreFromArchiveRequestObject{Body: new(artgen.RestoreFromArchiveJSONRequestBody)})
	if reply != nil {
		t.Fatalf("unavailable restore returned an acceptance: %v", reply)
	}
	retry := requireRestoreHTTPError(t, err, http.StatusServiceUnavailable)
	storekit.Same(t, "retry after", 1, retry.RetryAfterSeconds)
}

func TestUnitArchiveRestoreHistoryRefusesMissingOrUnreadableData(t *testing.T) {
	req := artgen.GetRestoreProcessStatusRequestObject{}
	api := ArchiveRestoreAPI{}
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	_, err := api.GetRestoreProcessStatus(t.Context(), req)
	storekit.WantErr(t, err, kernel.ErrUnauthenticated)
	invalid := req
	invalid.Params.To = new("-1")
	_, err = api.GetRestoreProcessStatus(ctx, invalid)
	requireRestoreHTTPError(t, err, http.StatusBadRequest)
	_, err = api.GetRestoreProcessStatus(ctx, req)
	requireRestoreHTTPError(t, err, http.StatusServiceUnavailable)

	fault := errors.New("private storage error")
	for _, firstPage := range []bool{false, true} {
		api.History = func(context.Context, time.Time, time.Time) (*kernel.Pages[model.ArchiveExecution], error) {
			if !firstPage {
				return nil, fault
			}
			return kernel.NewPages(func(context.Context, kernel.Page) ([]model.ArchiveExecution, string, error) {
				return nil, "", fault
			}, 1), nil
		}
		reply, err := api.GetRestoreProcessStatus(ctx, req)
		if reply != nil {
			t.Fatalf("failed history returned a stream: %v", reply)
		}
		status := requireRestoreHTTPError(t, err, http.StatusInternalServerError)
		if strings.Contains(status.Error(), fault.Error()) {
			t.Fatalf("history response disclosed its store error: %v", status)
		}
	}
}

func TestUnitArchiveRestoreHistoryDistinguishesUniformAndMixedDestinations(t *testing.T) {
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	s := ArchiveRestoreAPI{History: func(context.Context, time.Time, time.Time) (*kernel.Pages[model.ArchiveExecution], error) {
		return kernel.NewPages(func(context.Context, kernel.Page) ([]model.ArchiveExecution, string, error) {
			return []model.ArchiveExecution{
				{ID: 7, Destination: []byte(`{"configuration":"","mixed":true}`)},
				{ID: 8, Destination: []byte(`{"configuration":"fallback","path":"warm/sub"}`)},
			}, "", nil
		}, 1), nil
	}}
	out := storekit.Get[artgen.GetRestoreProcessStatusResponseObject](t)(s.GetRestoreProcessStatus(ctx, artgen.GetRestoreProcessStatusRequestObject{}))
	w := httptest.NewRecorder()
	storekit.Must(t, out.VisitGetRestoreProcessStatusResponse(w))
	var rows []artgen.ColdStorageRestoreExecutionStatus
	storekit.Must(t, json.Unmarshal(w.Body.Bytes(), &rows))
	storekit.Same(t, "history length", 2, len(rows))
	storekit.Same(t, "mixed destination configuration omitted", (*string)(nil), rows[0].DestinationConfiguration)
	storekit.Same(t, "mixed destination path omitted", (*string)(nil), rows[0].Destination)
	storekit.Same(t, "uniform destination path", new("warm/sub"), rows[1].Destination)
}

func TestUnitArchiveRestoreReplayBindingRefusesUnconfirmedExecution(t *testing.T) {
	const id = 71
	ctx := t.Context()
	req := artgen.RestoreFromArchiveRequestObject{}
	receipt := idempotency.ReplayReceipt{ResourceID: id}
	binding := (ArchiveRestoreAPI{}).KeyedBindings()["restoreFromArchive"]
	_, err := binding.Resource(ctx, req)
	storekit.WantErr(t, err, kernel.ErrUnauthenticated)
	storekit.WantErr(t, binding.Error(ctx, req, err), kernel.ErrUnauthenticated)
	_, err = binding.Reload(ctx, req, receipt)
	storekit.WantErr(t, err, kernel.ErrStore)

	invalid := errors.New("receipt execution belongs to another operation")
	binding = (ArchiveRestoreAPI{ConfirmReplay: func(_ context.Context, got int64) error {
		storekit.Same(t, "confirmed execution from receipt", int64(id), got)
		return invalid
	}}).KeyedBindings()["restoreFromArchive"]
	reply, err := binding.Reload(ctx, req, receipt)
	if reply != nil {
		t.Fatalf("invalid receipt returned a successful replay: %v", reply)
	}
	storekit.WantErr(t, err, invalid)
	requireRestoreHTTPError(t, binding.Error(ctx, req, err), http.StatusInternalServerError)
	conflict := apierror.New(http.StatusUnprocessableEntity, "different request")
	if got := binding.Error(ctx, req, conflict); got != conflict {
		t.Fatalf("replay remapped the keyed-request error: %v", got)
	}
}

func requireRestoreHTTPError(t *testing.T, err error, want int) *apierror.Error {
	t.Helper()
	var status *apierror.Error
	if !errors.As(err, &status) || status.Status != want {
		t.Fatalf("restore error = %v, want HTTP %d", err, want)
	}
	return status
}
