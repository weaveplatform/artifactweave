package retentionhttp

import (
	"testing"

	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/idempotency"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

func TestUnitSmartArchiveRoutesRequireTheRetentionService(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var api SmartArchiveRunsAPI
	_, err := api.RunSmartArchivingPolicy(ctx, artgen.RunSmartArchivingPolicyRequestObject{})
	storekit.WantErr(t, err, apierror.ErrNotImplemented)
	_, err = api.StopRunningSmartArchivingPolicy(ctx, artgen.StopRunningSmartArchivingPolicyRequestObject{})
	storekit.WantErr(t, err, apierror.ErrNotImplemented)
	_, err = api.StopAllRunningSmartArchivingPolicies(ctx, artgen.StopAllRunningSmartArchivingPoliciesRequestObject{})
	storekit.WantErr(t, err, apierror.ErrNotImplemented)
	_, err = api.DisableAllSmartArchivingPolicies(ctx, artgen.DisableAllSmartArchivingPoliciesRequestObject{})
	storekit.WantErr(t, err, apierror.ErrNotImplemented)
	_, err = api.ViewSmartArchivingPolicyRunSummaryReport(ctx, artgen.ViewSmartArchivingPolicyRunSummaryReportRequestObject{})
	storekit.WantErr(t, err, apierror.ErrNotImplemented)
	_, err = api.DownloadSmartArchivingPolicyRunReport(ctx, artgen.DownloadSmartArchivingPolicyRunReportRequestObject{})
	storekit.WantErr(t, err, apierror.ErrNotImplemented)
}

func TestUnitSmartArchiveRejectsInvalidKeyedRouterBindings(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	binding := (SmartArchiveRunsAPI{}).KeyedBindings()["runSmartArchivingPolicy"]
	for _, tc := range []struct {
		request any
		want    error
	}{
		{artgen.RunArchivePolicyRequestObject{}, errReplayRequest},
		{artgen.RunSmartArchivingPolicyRequestObject{}, apierror.ErrNotImplemented},
	} {
		_, err := binding.Resource(ctx, tc.request)
		storekit.WantErr(t, err, tc.want)
		_, err = binding.Reload(ctx, tc.request, idempotency.ReplayReceipt{})
		storekit.WantErr(t, err, tc.want)
	}
	_, err := binding.Fingerprint(ctx, artgen.RunArchivePolicyRequestObject{})
	storekit.WantErr(t, err, errReplayRequest)
}
