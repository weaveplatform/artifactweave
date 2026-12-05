package retentionhttp

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/idempotency"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/retention/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
)

func TestUnitLegacyArchiveHistoryParsesInclusiveMilliseconds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, value string
		upper       bool
		micros      int64
	}{
		{"epoch", "0", false, 0},
		{"negative_upper", "-1", true, -1},
		{"positive_upper", "42", true, 42999},
		{"first_partial_bucket_start", strconv.FormatInt(time.UnixMicro(math.MinInt64).UnixMilli(), 10), false, math.MinInt64},
		{"first_partial_bucket_end", strconv.FormatInt(time.UnixMicro(math.MinInt64).UnixMilli(), 10), true, math.MinInt64 - math.MinInt64%1000 - 1},
		{"last_partial_bucket_end", strconv.FormatInt(time.UnixMicro(math.MaxInt64).UnixMilli(), 10), true, math.MaxInt64},
		{"store_zero_instant", strconv.FormatInt((time.Time{}).UnixMilli(), 10), false, (time.Time{}).UnixMicro() + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := storekit.Get[time.Time](t)(archiveHistoryBound(&tc.value, tc.upper))
			if at.IsZero() || at.UnixMicro() != tc.micros {
				t.Fatalf("history bound = %v (%d), want %d microseconds", at, at.UnixMicro(), tc.micros)
			}
		})
	}
	if at := storekit.Get[time.Time](t)(archiveHistoryBound(nil, false)); !at.IsZero() {
		t.Fatalf("omitted bound = %v", at)
	}
	for _, raw := range []string{"", "1.25", "9223372036854775808", "9223372036854776", "-9223372036854777"} {
		_, err := archiveHistoryBound(&raw, false)
		wantLegacyResponseError(t, err, http.StatusBadRequest)
	}
}

func wantLegacyResponseError(t *testing.T, err error, status int) {
	t.Helper()
	var target *apierror.Error
	if !errors.As(err, &target) || target.Status != status {
		t.Fatalf("error = %v, want HTTP %d", err, status)
	}
}

func TestUnitLegacyArchiveHistoryChecksCallerAndMalformedFilters(t *testing.T) {
	t.Parallel()
	api := LegacyArchiveRunsAPI{Runs: &archive.Runs{
		Store: inmem.New(memtx.New()),
		Guard: func(context.Context) error { return nil },
		Authorize: func(context.Context, *kernel.CredentialReference) (archive.RunAuthority, error) {
			return nil, kernel.ErrForbidden
		},
	}}
	ctx := t.Context()
	_, err := api.GetArchivePolicyStatus(ctx, artgen.GetArchivePolicyStatusRequestObject{})
	storekit.WantErr(t, err, kernel.ErrUnauthenticated)
	admin := kernel.WithPrincipal(ctx, kernel.Principal{Name: "admin", Admin: true})
	for _, params := range []artgen.GetArchivePolicyStatusParams{
		{From: new("wrong")},
		{To: new("wrong")},
		{From: new("2"), To: new("1")},
		{SearchStr: new("unsafe\x00text")},
	} {
		_, err := api.GetArchivePolicyStatus(admin, artgen.GetArchivePolicyStatusRequestObject{Params: params})
		wantLegacyResponseError(t, err, http.StatusBadRequest)
	}
	_, err = api.GetArchivePolicyStatus(admin, artgen.GetArchivePolicyStatusRequestObject{})
	storekit.WantErr(t, err, kernel.ErrForbidden)
}

func TestUnitLegacyArchiveUnavailableRoutesAndMisboundReplay(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var runs LegacyArchiveRunsAPI
	_, err := runs.GetArchivePolicyStatus(ctx, artgen.GetArchivePolicyStatusRequestObject{})
	storekit.WantErr(t, err, apierror.ErrNotImplemented)
	_, err = runs.RunArchivePolicy(ctx, artgen.RunArchivePolicyRequestObject{})
	storekit.WantErr(t, err, apierror.ErrNotImplemented)
	_, err = runs.StopArchivePolicy(ctx, artgen.StopArchivePolicyRequestObject{})
	storekit.WantErr(t, err, apierror.ErrNotImplemented)
	b := runs.KeyedBindings()["runArchivePolicy"]
	for _, tc := range []struct {
		request any
		want    error
	}{
		{struct{}{}, errReplayRequest},
		{artgen.RunArchivePolicyRequestObject{}, apierror.ErrNotImplemented},
	} {
		_, err := b.Resource(ctx, tc.request)
		storekit.WantErr(t, err, tc.want)
		_, err = b.Reload(ctx, tc.request, idempotency.ReplayReceipt{})
		storekit.WantErr(t, err, tc.want)
	}
	_, err = (ArchivePreviewAPI{}).PreviewArchivePolicyByKey(ctx, artgen.PreviewArchivePolicyByKeyRequestObject{})
	storekit.WantErr(t, err, apierror.ErrNotImplemented)
	_, err = (ArchivePreviewAPI{Policies: &archive.Policies{}}).PreviewArchivePolicyByKey(ctx, artgen.PreviewArchivePolicyByKeyRequestObject{})
	wantLegacyResponseError(t, err, http.StatusServiceUnavailable)
}
