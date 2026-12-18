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
	"github.com/weaveplatform/artifactweave/internal/retention/core/restore"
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

// TestUnitArchiveRestoreHistoryShowsFailureReasons: failures is an optional
// extension, read only for an execution with failed artifacts, and a fault
// reading it answers 500 without disclosing the store error.
func TestUnitArchiveRestoreHistoryShowsFailureReasons(t *testing.T) {
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	var asked []int64
	fault := errors.New("private failure store error")
	s := ArchiveRestoreAPI{
		History: func(context.Context, time.Time, time.Time) (*kernel.Pages[model.ArchiveExecution], error) {
			return kernel.NewPages(func(context.Context, kernel.Page) ([]model.ArchiveExecution, string, error) {
				return []model.ArchiveExecution{{ID: 7}, {ID: 8, Failed: 2}, {ID: 9, Failed: 1}}, "", nil
			}, 3), nil
		},
		Failures: func(_ context.Context, id int64) ([]restore.FailedUnit, error) {
			asked = append(asked, id)
			if id == 8 {
				return []restore.FailedUnit{{Items: []string{"libs/v/a.jar", "libs/v/a.pom"}, Reason: "stays archived"}}, nil
			}
			return nil, nil
		},
	}
	out := storekit.Get[artgen.GetRestoreProcessStatusResponseObject](t)(s.GetRestoreProcessStatus(ctx, artgen.GetRestoreProcessStatusRequestObject{}))
	w := httptest.NewRecorder()
	storekit.Must(t, out.VisitGetRestoreProcessStatusResponse(w))
	var rows []map[string]any
	storekit.Must(t, json.Unmarshal(w.Body.Bytes(), &rows))
	storekit.Same(t, "failures read only where artifacts failed", []int64{8, 9}, asked)
	storekit.Same(t, "no failures key without failures", false, has(rows[0], "failures"))
	storekit.Same[any](t, "failure items and reason", []any{map[string]any{
		"items": []any{"libs/v/a.jar", "libs/v/a.pom"}, "reason": "stays archived",
	}}, rows[1]["failures"])
	storekit.Same(t, "no failures key when none is recorded", false, has(rows[2], "failures"))

	s.Failures = func(context.Context, int64) ([]restore.FailedUnit, error) { return nil, fault }
	_, err := s.GetRestoreProcessStatus(ctx, artgen.GetRestoreProcessStatusRequestObject{})
	status := requireRestoreHTTPError(t, err, http.StatusInternalServerError)
	if strings.Contains(status.Error(), fault.Error()) {
		t.Fatalf("history response disclosed its failure store error: %v", status)
	}
}

func has(row map[string]any, key string) bool {
	_, ok := row[key]
	return ok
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

func TestUnitSmartRestoreReplayBindingScopesByProject(t *testing.T) {
	const id = 72
	ctx := t.Context()
	project := "team"
	req := artgen.RestoreArchivedPackagesRequestObject{Params: artgen.RestoreArchivedPackagesParams{ProjectKey: &project}}
	receipt := idempotency.ReplayReceipt{ResourceID: id}

	// Unwired: every step refuses as a store fault, and another operation's
	// request is refused before any wiring is read.
	binding := (ArchiveRestoreAPI{}).KeyedBindings()["restoreArchivedPackages"]
	storekit.WantErr(t, binding.Guard(ctx), kernel.ErrStore)
	_, err := binding.Resource(ctx, req)
	storekit.WantErr(t, err, kernel.ErrStore)
	_, err = binding.Reload(ctx, req, receipt)
	storekit.WantErr(t, err, kernel.ErrStore)
	_, err = binding.Resource(ctx, struct{}{})
	storekit.WantErr(t, err, errReplayRequest)
	_, err = binding.Reload(ctx, struct{}{}, receipt)
	storekit.WantErr(t, err, errReplayRequest)

	refused := errors.New("not this project's administrator")
	var authorized, confirmed string
	binding = (ArchiveRestoreAPI{
		SmartGuard:     func(context.Context) error { return nil },
		SmartAuthorize: func(_ context.Context, key string) error { authorized = key; return nil },
		SmartConfirm: func(_ context.Context, key string, got int64) error {
			confirmed = key
			storekit.Same(t, "confirmed run summary from receipt", int64(id), got)
			return nil
		},
	}).KeyedBindings()["restoreArchivedPackages"]
	storekit.Must(t, binding.Guard(ctx))
	resource, err := binding.Resource(ctx, req)
	storekit.Must(t, err)
	storekit.Same(t, "resource is the project scope", any(struct{ ProjectKey string }{"team"}), resource)
	reply, err := binding.Reload(ctx, req, receipt)
	storekit.Must(t, err)
	storekit.Same(t, "replay answers the first run summary", any(smartRestoreAccepted(id)), reply)
	storekit.Same(t, "authorized scope", "team", authorized)
	storekit.Same(t, "confirmed scope", "team", confirmed)

	binding = (ArchiveRestoreAPI{
		SmartAuthorize: func(context.Context, string) error { return refused },
		SmartConfirm:   func(context.Context, string, int64) error { return refused },
	}).KeyedBindings()["restoreArchivedPackages"]
	_, err = binding.Resource(ctx, req)
	storekit.WantErr(t, err, refused)
	_, err = binding.Reload(ctx, req, receipt)
	storekit.WantErr(t, err, refused)
	requireRestoreHTTPError(t, binding.Error(ctx, req, err), http.StatusInternalServerError)
	conflict := apierror.New(http.StatusUnprocessableEntity, "different request")
	if got := binding.Error(ctx, req, conflict); got != conflict {
		t.Fatalf("replay remapped the keyed-request error: %v", got)
	}
}
