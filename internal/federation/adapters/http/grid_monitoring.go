package federationhttp

import (
	"context"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/topology"
	gridgen "github.com/weaveplatform/artifactweave/internal/platform/gen/grid"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// EntityMonitor is Grid monitoring (topology.Monitor), administrators only.
type EntityMonitor interface {
	Entities(ctx context.Context, key string, q topology.EntityQuery) (topology.EntityPage, error)
	Summary(ctx context.Context, key string, w topology.Window, system bool) (topology.Summary, error)
	Entity(ctx context.Context, key, typ, id string) (topology.MonitoredEntity, error)
}

// GetMonitoringEntityList lists one type's entities with their status at
// each target, administrators only.
func (g GridAPI) GetMonitoringEntityList(
	ctx context.Context,
	req gridgen.GetMonitoringEntityListRequestObject,
) (gridgen.GetMonitoringEntityListResponseObject, error) {
	if g.Monitoring == nil {
		return nil, apierror.ErrNotImplemented
	}
	p := req.Params
	q := topology.EntityQuery{
		Type:     string(p.EntityType),
		Sources:  idList(p.SourceJpds),
		Targets:  idList(p.TargetJpds),
		Window:   topology.Window{After: p.ModifiedAfter, Before: p.ModifiedBefore},
		Search:   deref(p.Search),
		PageSize: deref(p.PageSize),
	}
	if p.Status != nil {
		q.Status = string(*p.Status)
	}
	q.PageToken = deref(p.PageToken)
	if p.PageSize != nil && *p.PageSize < 1 {
		// Zero is the service's default; the request named it, so refuse it.
		q.PageSize = -1
	}
	page, err := g.Monitoring.Entities(ctx, req.Key, q)
	if err != nil {
		return nil, topologyError(ctx, err)
	}
	out := gridgen.GetMonitoringEntityList200JSONResponse{
		Entities:      make([]gridgen.EntityListItem, 0, len(page.Entities)),
		NextPageToken: page.Next,
		TotalCount:    int64(page.Total),
	}
	for _, e := range page.Entities {
		targets := targetsWire(e.Targets)
		out.Entities = append(out.Entities, gridgen.EntityListItem{EntityId: e.ID, EntityType: e.Type, Targets: &targets})
	}
	return out, nil
}

// GetMonitoringSummary counts each type's entities by status,
// administrators only.
func (g GridAPI) GetMonitoringSummary(
	ctx context.Context,
	req gridgen.GetMonitoringSummaryRequestObject,
) (gridgen.GetMonitoringSummaryResponseObject, error) {
	if g.Monitoring == nil {
		return nil, apierror.ErrNotImplemented
	}
	p := req.Params
	system := p.ShowSystemEntities != nil && *p.ShowSystemEntities
	s, err := g.Monitoring.Summary(ctx, req.Key, topology.Window{After: p.ModifiedAfter, Before: p.ModifiedBefore}, system)
	if err != nil {
		return nil, topologyError(ctx, err)
	}
	out := gridgen.GetMonitoringSummary200JSONResponse{
		Timestamp: s.At, EntityTypes: make([]gridgen.EntityTypeSummary, 0, len(s.Types)),
	}
	for _, c := range s.Types {
		out.EntityTypes = append(out.EntityTypes, gridgen.EntityTypeSummary{
			EntityType: c.Type,
			Counts:     gridgen.StatusCounts{Failure: c.Failure, InProgress: c.InProgress, Success: c.Success},
		})
	}
	return out, nil
}

// GetMonitoringEntityDetail reads one entity's status at every target,
// administrators only.
func (g GridAPI) GetMonitoringEntityDetail(
	ctx context.Context,
	req gridgen.GetMonitoringEntityDetailRequestObject,
) (gridgen.GetMonitoringEntityDetailResponseObject, error) {
	if g.Monitoring == nil {
		return nil, apierror.ErrNotImplemented
	}
	e, err := g.Monitoring.Entity(ctx, req.Key, string(req.EntityType), req.EntityId)
	if err != nil {
		return nil, topologyError(ctx, err)
	}
	return gridgen.GetMonitoringEntityDetail200JSONResponse{
		EntityId: e.ID, EntityType: e.Type, Targets: targetsWire(e.Targets),
	}, nil
}

// targetsWire writes every target with its names, and the description
// and time only when there is one.
func targetsWire(in []topology.TargetStatus) []gridgen.TargetSyncStatus {
	out := make([]gridgen.TargetSyncStatus, 0, len(in))
	for _, t := range in {
		w := gridgen.TargetSyncStatus{
			SourceJpdId: t.Source, SourceSiteName: &t.SourceName,
			TargetJpdId: t.Target, TargetSiteName: &t.TargetName,
			Status: gridgen.TargetSyncStatusStatus(t.Status),
		}
		if t.Description != "" {
			w.StatusDescription = &t.Description
		}
		if !t.Modified.IsZero() {
			m := t.Modified.UTC().Truncate(time.Millisecond)
			w.Modified = &m
		}
		out = append(out, w)
	}
	return out
}

// idList splits a comma-separated id list; nil, which is every id, when
// the parameter is absent or names none.
func idList(p *string) []string {
	if p == nil {
		return nil
	}
	var out []string
	for id := range strings.SplitSeq(*p, ",") {
		if id = strings.TrimSpace(id); id != "" {
			out = append(out, id)
		}
	}
	return out
}

