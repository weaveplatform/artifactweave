package retentionhttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/idempotency"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/restore"
)

// ArchiveRestoreAPI serves archive restore admission and history.
type ArchiveRestoreAPI struct {
	Legacy        func(context.Context, model.RestoreRequest) (model.ArchiveExecution, error)
	Smart         func(context.Context, string, model.RestoreRequest) (model.ArchiveExecution, error)
	Search        func(context.Context, string, artapi.ArchivedPackageQuery) ([]artapi.ArchivedPackageVersion, error)
	History       func(context.Context, time.Time, time.Time) (*kernel.Pages[model.ArchiveExecution], error)
	Failures      func(context.Context, int64) ([]restore.FailedUnit, error)
	GuardReplay   func(context.Context) error
	ConfirmReplay func(context.Context, int64) error
	// The Smart restore's keyed replay: its scope check and receipt
	// confirmation, by the request's projectKey.
	SmartGuard     func(context.Context) error
	SmartAuthorize func(context.Context, string) error
	SmartConfirm   func(context.Context, string, int64) error
}

// RestoreFromArchive admits a legacy restore and returns its durable string ID.
func (s ArchiveRestoreAPI) RestoreFromArchive(
	ctx context.Context, req artgen.RestoreFromArchiveRequestObject,
) (artgen.RestoreFromArchiveResponseObject, error) {
	if _, err := kernel.RequireAdmin(ctx); err != nil {
		return nil, fmt.Errorf("authorize legacy archive restore: %w", err)
	}
	if req.Body == nil {
		return nil, httpkit.BadRequestf("an archive restore request is required")
	}
	if s.Legacy == nil {
		return nil, restoreError(ctx, artapi.ErrColdTierUnavailable)
	}
	b := req.Body
	e, err := s.Legacy(ctx, model.RestoreRequest{
		Type: model.RestoreType(b.RestoreType), Items: b.ItemsToRestore,
		ToOriginal: httpkit.Deref(b.RestoreToOriginal), AddNamespace: b.AddNamespace == nil || *b.AddNamespace,
		CentralPath: httpkit.Deref(b.CentralDestinationPath), FallbackPath: httpkit.Deref(b.FallbackDestinationPath),
	})
	if err != nil {
		return nil, restoreError(ctx, err)
	}
	idempotency.Report(ctx, e.ID)
	return restoreAccepted(e.ID), nil
}

// restoreInitialized is RESTORE_OPERATION_INITIALIZED_SUCCESSFULLY in 7.161.26
// [S], which the restorefromarchive reference quotes for its 202 [D]; the Smart
// package restore answers it too [I].
const restoreInitialized = "Restore process was initialized successfully."

func restoreAccepted(executionID int64) artgen.RestoreFromArchive202JSONResponse {
	id, message := strconv.FormatInt(executionID, 10), restoreInitialized
	return artgen.RestoreFromArchive202JSONResponse{RestoreOperationId: &id, Response: &message}
}

// GetRestoreProcessStatus lists only restores in the requested window.
func (s ArchiveRestoreAPI) GetRestoreProcessStatus(
	ctx context.Context, req artgen.GetRestoreProcessStatusRequestObject,
) (artgen.GetRestoreProcessStatusResponseObject, error) {
	if _, err := kernel.RequireAdmin(ctx); err != nil {
		return nil, fmt.Errorf("authorize archive restore history: %w", err)
	}
	from, err := historyBound(req.Params.From)
	if err != nil {
		return nil, restoreError(ctx, err)
	}
	to, err := historyBound(req.Params.To)
	if err != nil {
		return nil, restoreError(ctx, err)
	}
	if s.History == nil {
		return nil, restoreError(ctx, artapi.ErrColdTierUnavailable)
	}
	pages, err := s.History(ctx, from, to)
	if err != nil {
		return nil, restoreError(ctx, err)
	}
	list, err := httpkit.StreamList(ctx, pages, func(row model.ArchiveExecution) (artgen.ColdStorageRestoreExecutionStatus, bool, error) {
		out := restoreExecutionStatus(row)
		if row.Failed == 0 || s.Failures == nil {
			return out, true, nil
		}
		failed, err := s.Failures(ctx, row.ID)
		if err != nil {
			return out, false, err
		}
		if len(failed) != 0 {
			failures := make([]artgen.ColdStorageRestoreFailure, 0, len(failed))
			for _, f := range failed {
				failures = append(failures, artgen.ColdStorageRestoreFailure{Items: f.Items, Reason: f.Reason})
			}
			out.Failures = &failures
		}
		return out, true, nil
	}, httpkit.ListOptions{})
	if err != nil {
		return nil, restoreError(ctx, err)
	}
	return restoreHistoryList{list}, nil
}

type restoreHistoryList struct{ *httpkit.ListStream }

func (r restoreHistoryList) VisitGetRestoreProcessStatusResponse(w http.ResponseWriter) error {
	return r.Write(w) //nolint:wrapcheck // the streaming response owns the write
}

func historyBound(raw *string) (time.Time, error) {
	if raw == nil {
		return time.Time{}, nil
	}
	ms, err := strconv.ParseInt(*raw, 10, 64)
	if err != nil || ms < 0 || ms > time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC).UnixMilli() {
		return time.Time{}, fmt.Errorf("restore history bounds are epoch milliseconds: %w", model.ErrInvalidRestore)
	}
	return time.UnixMilli(ms).UTC(), nil
}

func restoreExecutionStatus(row model.ArchiveExecution) artgen.ColdStorageRestoreExecutionStatus {
	state, progress := artgen.ColdStorageRestoreExecutionStatusState(row.State), row.Progress()
	id := strconv.FormatInt(row.ID, 10)
	out := artgen.ColdStorageRestoreExecutionStatus{
		RestoreOperationId: &id, State: &state, ProgressPercentage: &progress, CompletedNumberOfArtifacts: &row.Completed,
		FailedNumberOfArtifacts: &row.Failed, TotalNumberOfArtifacts: &row.Total,
		TotalByteSize: &row.TotalBytes, SuccessByteSize: &row.SuccessBytes, FailureByteSize: &row.FailureBytes,
	}
	if !row.Started.IsZero() {
		at := row.Started.UnixMilli()
		out.StartTime = &at
	}
	if !row.Finished.IsZero() {
		at := row.Finished.UnixMilli()
		out.FinishTime = &at
	}
	var destination restore.Destination
	if len(row.Destination) != 0 && json.Unmarshal(row.Destination, &destination) == nil {
		if destination.Configuration != "" {
			out.DestinationConfiguration = &destination.Configuration
		}
		if destination.Path != "" {
			out.Destination = &destination.Path
		}
	}
	return out
}

func restoreError(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, kernel.ErrUnauthenticated), errors.Is(err, kernel.ErrBadCredentials), errors.Is(err, kernel.ErrForbidden):
		return fmt.Errorf("archive restore authority: %w", err)
	case errors.Is(err, artapi.ErrColdTierUnavailable):
		retry := apierror.New(http.StatusServiceUnavailable, "cold storage is unavailable")
		retry.RetryAfterSeconds = 1
		return retry
	case errors.Is(err, model.ErrInvalidRestore), errors.Is(err, kernel.ErrInvalid), errors.Is(err, kernel.ErrNotFound),
		errors.Is(err, kernel.ErrConflict):
		return httpkit.BadRequestf("%s", err)
	default:
		httpkit.NoteCause(ctx, err)
		return apierror.New(http.StatusInternalServerError, "internal error")
	}
}
