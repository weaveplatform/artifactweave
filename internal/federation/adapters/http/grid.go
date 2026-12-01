package federationhttp

import (
	"context"
	"errors"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/topology"
	gridgen "github.com/weaveplatform/artifactweave/internal/platform/gen/grid"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// JPDLister is the administrator's JPD listing (topology.Service).
type JPDLister interface {
	List(ctx context.Context, f topology.Filter) ([]api.JPD, error)
}

// GridAPI serves the Grid operations P14 implements; the router keeps the
// generated 501 for the rest.
type GridAPI struct {
	JPDs       JPDLister
	Topologies TopologyManager
	Monitoring EntityMonitor
}

// licenseType is the one licence entry every JPD reports: the spec has
// "always one entry", and an artifactweave instance holds no JFrog licence.
const licenseType = "artifactweave"

// ListJPDs lists this instance and its paired peers (decision 0025, "JPD
// means peer"), administrators only.
func (g GridAPI) ListJPDs(
	ctx context.Context,
	req gridgen.ListJPDsRequestObject,
) (gridgen.ListJPDsResponseObject, error) {
	if g.JPDs == nil {
		return nil, apierror.ErrNotImplemented
	}
	var f topology.Filter
	p := req.Params
	if p.Name != nil {
		f.Name = *p.Name
	}
	if p.Url != nil {
		f.URL = *p.Url
	}
	if p.Tag != nil {
		f.Tag = *p.Tag
	}
	if p.Status != nil {
		f.Status = api.JPDStatus(*p.Status)
	}
	jpds, err := g.JPDs.List(ctx, f)
	if err != nil {
		return nil, gridError(ctx, err)
	}
	out := make(gridgen.ListJPDs200JSONResponse, 0, len(jpds))
	for _, j := range jpds {
		out = append(out, jpdWire(j))
	}
	return out, nil
}

// jpdWire writes every field, empty ones included, so a client tells an
// unset location from a field this server does not report.
func jpdWire(j api.JPD) gridgen.JPDResponse {
	code := gridgen.JPDStatusCode(j.Status)
	return gridgen.JPDResponse{
		Id: &j.ID, Name: &j.Name, Url: &j.URL,
		// A peer reports no base URL of its own over the peer protocol, so
		// the one it paired with is both.
		BaseUrl: &j.URL,
		Local:   &j.Local,
		Status:  &gridgen.JPDStatus{Code: &code, Message: &j.StatusMessage},
		Location: &gridgen.JPDLocation{
			CityName: &j.Location.CityName, CountryCode: &j.Location.CountryCode,
		},
		Licenses: &[]gridgen.License{{Type: new(licenseType)}},
	}
}

// gridError renders a JPD listing error in Grid's envelope: refusals carry
// their status, an invalid filter is 400 with the offending field named in
// details, and anything else is a 500 whose cause goes to the log.
func gridError(ctx context.Context, err error) error {
	var typed *apierror.Error
	switch {
	case errors.Is(err, topology.ErrInvalidFilter):
		e := apierror.New(http.StatusBadRequest, "Invalid JPD filter")
		e.Detail = []string{"status: must be one of ONLINE, OFFLINE, PARTIAL, UNAUTHORIZED"}
		return e
	case errors.As(err, &typed) && typed.Status < http.StatusInternalServerError:
		return err
	default:
		httpkit.NoteCause(ctx, err)
		return apierror.New(http.StatusInternalServerError, "internal error")
	}
}
