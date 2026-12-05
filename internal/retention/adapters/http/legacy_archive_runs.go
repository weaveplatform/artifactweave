package retentionhttp

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/idempotency"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// LegacyArchiveRunsAPI serves the platform-only legacy archive lifecycle.
type LegacyArchiveRunsAPI struct{ Runs *archive.Runs }

const legacyArchiveAccepted = artgen.RunArchivePolicy202TextResponse("Execution was submitted successfully and will start in the background.")

// KeepsLegacyArchiveHistoryQuery retains malformed queries that the generated
// binder would silently discard.
func KeepsLegacyArchiveHistoryQuery(r *http.Request) bool {
	return r.Method == http.MethodGet && r.URL.Path == "/artifactory/api/retention/archive/executions"
}

// RunArchivePolicy acknowledges a durable admission without waiting for the mover.
func (s LegacyArchiveRunsAPI) RunArchivePolicy(
	ctx context.Context, req artgen.RunArchivePolicyRequestObject,
) (artgen.RunArchivePolicyResponseObject, error) {
	if s.Runs == nil {
		return nil, apierror.ErrNotImplemented
	}
	run, err := s.Runs.ManualRun(ctx, model.ArchiveRetentionV1, req.PolicyKey, false)
	if err != nil {
		return nil, archivePolicyError(ctx, err)
	}
	idempotency.Report(ctx, run.ID)
	return legacyArchiveAccepted, nil
}

// GetArchivePolicyStatus returns the complete legacy-only history in store order.
func (s LegacyArchiveRunsAPI) GetArchivePolicyStatus(
	ctx context.Context, req artgen.GetArchivePolicyStatusRequestObject,
) (artgen.GetArchivePolicyStatusResponseObject, error) {
	if s.Runs == nil {
		return nil, apierror.ErrNotImplemented
	}
	if _, err := kernel.RequireAdmin(ctx); err != nil {
		return nil, err //nolint:wrapcheck // use the router's authorization profile
	}
	if _, err := url.ParseQuery(httpkit.RawSearchQuery(ctx)); err != nil {
		return nil, httpkit.BadRequestf("invalid archive history query")
	}
	from, err := archiveHistoryBound(req.Params.From, false)
	if err != nil {
		return nil, err
	}
	to, err := archiveHistoryBound(req.Params.To, true)
	if err != nil {
		return nil, err
	}
	if !from.IsZero() && !to.IsZero() && from.After(to) {
		return nil, httpkit.BadRequestf("from must be at or before to")
	}
	search := httpkit.Deref(req.Params.SearchStr)
	if !utf8.ValidString(search) || strings.ContainsRune(search, 0) {
		return nil, httpkit.BadRequestf("searchStr must be valid text")
	}
	runs, err := s.Runs.LegacyHistory(ctx, from, to, search)
	if err != nil {
		return nil, archivePolicyError(ctx, err)
	}
	out := make(artgen.GetArchivePolicyStatus200JSONResponse, len(runs))
	for i, run := range runs {
		out[i] = legacyExecutionStatus(run)
	}
	return out, nil
}

func archiveHistoryBound(raw *string, upper bool) (time.Time, error) {
	if raw == nil {
		return time.Time{}, nil
	}
	const minMillis, maxMillis = math.MinInt64/1000 - 1, math.MaxInt64 / 1000
	ms, err := strconv.ParseInt(*raw, 10, 64)
	if err != nil || ms < minMillis || ms > maxMillis {
		return time.Time{}, httpkit.BadRequestf("from and to must be epoch milliseconds within the supported timestamp range")
	}
	// The first and last wire milliseconds can contain a partial bucket
	// at the edges of the store's signed microsecond representation.
	var micros int64
	switch {
	case ms == minMillis && upper:
		micros = math.MinInt64 - math.MinInt64%1000 - 1
	case ms == minMillis:
		micros = math.MinInt64
	case ms == maxMillis && upper:
		micros = math.MaxInt64
	default:
		micros = ms * 1000
		if upper {
			micros += 999
		}
	}
	at := time.UnixMicro(micros).UTC()
	if at.IsZero() {
		// Stores reserve the zero instant for absent timestamps.
		at = at.Add(time.Microsecond)
	}
	return at, nil
}

// StopArchivePolicy requests a cooperative stop and acknowledges the intent.
func (s LegacyArchiveRunsAPI) StopArchivePolicy(
	ctx context.Context, req artgen.StopArchivePolicyRequestObject,
) (artgen.StopArchivePolicyResponseObject, error) {
	if s.Runs == nil {
		return nil, apierror.ErrNotImplemented
	}
	if err := s.Runs.StopPolicy(ctx, model.ArchiveRetentionV1, req.PolicyKey); err != nil {
		return nil, archivePolicyError(ctx, err)
	}
	return artgen.StopArchivePolicy202Response{}, nil
}

func legacyExecutionStatus(e model.ArchiveExecution) artgen.ArchiveExecutionStatus {
	out := artgen.ArchiveExecutionStatus{
		PolicyKey:                  &e.PolicyKey,
		State:                      new(artgen.ArchiveExecutionStatusState(e.State)),
		ProgressPercentage:         new(e.Progress()),
		TotalNumberOfArtifacts:     &e.Total,
		CompletedNumberOfArtifacts: &e.Completed,
		FailedNumberOfArtifacts:    &e.Failed,
		TotalByteSize:              &e.TotalBytes,
		SuccessByteSize:            &e.SuccessBytes,
		FailureByteSize:            &e.FailureBytes,
	}
	if !e.Started.IsZero() {
		out.StartTime = new(e.Started.UnixMilli())
	}
	if !e.Finished.IsZero() {
		out.FinishTime = new(e.Finished.UnixMilli())
	}
	return out
}
