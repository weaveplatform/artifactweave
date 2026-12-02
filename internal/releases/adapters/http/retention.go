package releaseshttp

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"time"

	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
	"github.com/weaveplatform/artifactweave/internal/releases/core/retention"
)

// The retention routes whose raw query or body the router keeps.
const (
	retentionEnablePath = "/artifactory/api/v1/bundle/retention/config/enable"
	retentionReportPath = "/artifactory/api/v1/bundle/retention/report"
	retentionAuditPath  = "/artifactory/api/v1/bundle/retention/audit"
)

// GetRetentionPolicyConfiguration answers the configuration under its wire
// names; the cron is left out until one is set.
func (s ReleaseBundlesAPI) GetRetentionPolicyConfiguration(
	ctx context.Context, _ artgen.GetRetentionPolicyConfigurationRequestObject,
) (artgen.GetRetentionPolicyConfigurationResponseObject, error) {
	svc, err := s.retention(ctx)
	if err != nil {
		return nil, err
	}
	c, err := svc.Config(ctx)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	out := artgen.GetRetentionPolicyConfiguration200JSONResponse{
		Automatic:                           &c.Automatic,
		NumOfVersionsToKeepPerReleaseBundle: &c.VersionsToKeepPerReleaseBundle,
		MaxDaysToKeep:                       &c.MaxDaysToKeep,
		MaxDeletionsPerBackgroundRun:        &c.MaxDeletionsPerBackgroundRun,
	}
	if c.CronPattern != "" {
		out.CronPattern = &c.CronPattern
	}
	return out, nil
}

// SetRetentionPolicyConfiguration changes the fields the body sends, 200;
// a negative value or an invalid Quartz cron answers 400.
func (s ReleaseBundlesAPI) SetRetentionPolicyConfiguration(
	ctx context.Context, req artgen.SetRetentionPolicyConfigurationRequestObject,
) (artgen.SetRetentionPolicyConfigurationResponseObject, error) {
	svc, err := s.retention(ctx)
	if err != nil {
		return nil, err
	}
	body := httpkit.Deref(req.Body)
	err = svc.UpdateConfig(ctx, retention.Update{
		Automatic:                      body.Automatic,
		VersionsToKeepPerReleaseBundle: body.NumOfVersionsToKeepPerReleaseBundle,
		MaxDaysToKeep:                  body.MaxDaysToKeep,
		CronPattern:                    body.CronPattern,
		MaxDeletionsPerBackgroundRun:   body.MaxDeletionsPerBackgroundRun,
	})
	if err != nil {
		return nil, apiError(ctx, err)
	}
	return artgen.SetRetentionPolicyConfiguration200Response{}, nil
}

// QueryStatusOfRetentionService answers {enable}.
func (s ReleaseBundlesAPI) QueryStatusOfRetentionService(
	ctx context.Context, _ artgen.QueryStatusOfRetentionServiceRequestObject,
) (artgen.QueryStatusOfRetentionServiceResponseObject, error) {
	svc, err := s.retention(ctx)
	if err != nil {
		return nil, err
	}
	c, err := svc.Config(ctx)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	return artgen.QueryStatusOfRetentionService200JSONResponse{Enable: &c.Enabled}, nil
}

// SetRetentionPoliciesToEnabled enables or disables retention, 200. The
// spec requires enable, and the generated binder reads a missing one as
// false, which would disable retention unasked, so the raw body is read.
func (s ReleaseBundlesAPI) SetRetentionPoliciesToEnabled(
	ctx context.Context, req artgen.SetRetentionPoliciesToEnabledRequestObject,
) (artgen.SetRetentionPoliciesToEnabledResponseObject, error) {
	svc, err := s.retention(ctx)
	if err != nil {
		return nil, err
	}
	var enable *bool
	if req.Body != nil {
		enable = &req.Body.Enable
	}
	if raw := httpkit.RawBody(ctx); raw != nil {
		var body struct {
			Enable *bool `json:"enable"`
		}
		if err := json.NewDecoder(bytes.NewReader(raw)).Decode(&body); err != nil {
			return nil, httpkit.BadRequestf("invalid retention state: %v", err)
		}
		enable = body.Enable
	}
	if enable == nil {
		return nil, httpkit.BadRequestf("enable is required")
	}
	if err := svc.SetEnabled(ctx, *enable); err != nil {
		return nil, apiError(ctx, err)
	}
	return artgen.SetRetentionPoliciesToEnabled200Response{}, nil
}

// refs converts a body's version list.
func refs(list []struct {
	BundleName    string `json:"bundle_name"`
	BundleVersion string `json:"bundle_version"`
},
) []retention.Ref {
	out := make([]retention.Ref, len(list))
	for i, r := range list {
		out[i] = retention.Ref{Name: r.BundleName, Version: r.BundleVersion}
	}
	return out
}

// MarkReleaseBundlesToKeepOrDontKeep applies keep and unkeep, 200 with an
// empty object; 404 for an unknown version, changing nothing, and 405
// while retention is disabled.
func (s ReleaseBundlesAPI) MarkReleaseBundlesToKeepOrDontKeep(
	ctx context.Context, req artgen.MarkReleaseBundlesToKeepOrDontKeepRequestObject,
) (artgen.MarkReleaseBundlesToKeepOrDontKeepResponseObject, error) {
	svc, err := s.retention(ctx)
	if err != nil {
		return nil, err
	}
	body := httpkit.Deref(req.Body)
	if err := svc.Keep(ctx, refs(httpkit.Deref(body.Keep)), refs(httpkit.Deref(body.Unkeep))); err != nil {
		return nil, apiError(ctx, err)
	}
	return artgen.MarkReleaseBundlesToKeepOrDontKeep200JSONResponse{}, nil
}

// nextOffsetLink names the page after one of n entries from offset of
// total, keeping the query the client sent; nil on the last page.
func nextOffsetLink(ctx context.Context, path string, offset, n, total int) *string {
	if offset+n >= total || n == 0 {
		return nil
	}
	return httpkit.PtrTo(httpkit.NextLink(path, httpkit.RawSearchQuery(ctx), "offset", strconv.Itoa(offset+n)))
}

// epochMillis is t in epoch milliseconds, nil for a zero time.
func epochMillis(t time.Time) *int {
	if t.IsZero() {
		return nil
	}
	return httpkit.PtrTo(int(t.UnixMilli()))
}

// GetConfiguredRetentionPoliciesList answers one page of a rule's
// candidates with their total, and a Link to the next page while more
// follow; 405 while retention is disabled.
func (s ReleaseBundlesAPI) GetConfiguredRetentionPoliciesList(
	ctx context.Context, req artgen.GetConfiguredRetentionPoliciesListRequestObject,
) (artgen.GetConfiguredRetentionPoliciesListResponseObject, error) {
	svc, err := s.retention(ctx)
	if err != nil {
		return nil, err
	}
	body, p := httpkit.Deref(req.Body), req.Params
	r := retention.Report{
		Rule: model.RetentionRule(body.Type), IncludeKeep: httpkit.Deref(body.IncludeKeep),
		Pattern: httpkit.Deref(p.Pattern), OrderBy: port.CandidateOrder(httpkit.Deref(p.OrderBy)),
		Direction: port.Direction(httpkit.Deref(p.Direction)),
		Offset:    httpkit.Deref(p.Offset), Limit: httpkit.Deref(p.Limit),
	}
	page, total, err := svc.Report(ctx, r)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	out := artgen.GetConfiguredRetentionPoliciesList200JSONResponse{}
	items := sized(out.Body.Items, len(page))
	for i, c := range page {
		// The version's time is its creation, or its receipt for a
		// received version, so both times are the same instant.
		at := epochMillis(c.Created)
		items[i].BundleName, items[i].BundleVersion = httpkit.PtrTo(c.BundleName), httpkit.PtrTo(c.BundleVersion)
		items[i].CreationTime, items[i].DistributionTime, items[i].Keep = at, at, httpkit.PtrTo(c.Keep)
	}
	out.Body.Items, out.Body.Total = &items, &total
	out.Headers.Link = nextOffsetLink(ctx, retentionReportPath, r.Offset, len(page), total)
	return out, nil
}

// DeleteReleaseBundles deletes the listed versions, kept ones skipped, 200
// with an empty object; a dry run checks the request and deletes nothing.
// 404 for an unknown version, deleting nothing, and 405 while retention is
// disabled.
func (s ReleaseBundlesAPI) DeleteReleaseBundles(
	ctx context.Context, req artgen.DeleteReleaseBundlesRequestObject,
) (artgen.DeleteReleaseBundlesResponseObject, error) {
	svc, err := s.retention(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, httpkit.BadRequestf("the body must list the versions to delete")
	}
	if _, err := svc.Delete(ctx, refs(*req.Body), httpkit.Deref(req.Params.DryRun)); err != nil {
		return nil, apiError(ctx, err)
	}
	return artgen.DeleteReleaseBundles200JSONResponse{}, nil
}

// GetRetentionOperationsHistory answers one page of the audit with its
// total, and a Link to the next page while more follow; 405 while
// retention is disabled.
func (s ReleaseBundlesAPI) GetRetentionOperationsHistory(
	ctx context.Context, req artgen.GetRetentionOperationsHistoryRequestObject,
) (artgen.GetRetentionOperationsHistoryResponseObject, error) {
	svc, err := s.retention(ctx)
	if err != nil {
		return nil, err
	}
	p := req.Params
	q := port.AuditQuery{
		Offset: httpkit.Deref(p.Offset), Limit: httpkit.Deref(p.Limit),
		OrderBy: port.AuditOrder(httpkit.Deref(p.OrderBy)), Direction: port.Direction(httpkit.Deref(p.Direction)),
	}
	page, total, err := svc.Audit(ctx, q)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	out := artgen.GetRetentionOperationsHistory200JSONResponse{}
	items := sized(out.Body.Items, len(page))
	for i, a := range page {
		items[i].BundleName, items[i].BundleVersion = httpkit.PtrTo(a.BundleName), httpkit.PtrTo(a.BundleVersion)
		items[i].CreatedBy = httpkit.PtrTo(a.CreatedBy)
		items[i].Operation = httpkit.PtrTo(artgen.GetRetentionOperationsHistory200JSONResponseBodyItemsOperation(a.Operation))
		if !a.Created.IsZero() {
			items[i].Created = httpkit.PtrTo(a.Created.UTC())
		}
	}
	out.Body.Items, out.Body.Total = &items, &total
	out.Headers.Link = nextOffsetLink(ctx, retentionAuditPath, q.Offset, len(page), total)
	return out, nil
}
