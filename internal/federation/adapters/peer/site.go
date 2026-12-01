package peer

import (
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	peergen "github.com/weaveplatform/artifactweave/internal/platform/gen/peer"
	peerclient "github.com/weaveplatform/artifactweave/pkg/client/peer"
)

// This file carries a DistributionSite, an instance's report of its
// distribution settings (peer protocol 1.2), between the pairing service
// and the wire. An empty city or country code is left off the wire, as the
// spec has it absent when not set; nil, a 1.1 peer's missing object, stays
// nil, so the pairing service can tell no report from an empty one.

func siteFromServer(in *peergen.DistributionSite) *model.DistributionSite {
	if in == nil {
		return nil
	}
	return &model.DistributionSite{
		EdgeRole: in.EdgeRole, SiteName: in.SiteName, CityName: deref(in.CityName), CountryCode: deref(in.CountryCode),
	}
}

func siteToServer(in *model.DistributionSite) *peergen.DistributionSite {
	if in == nil {
		return nil
	}
	return &peergen.DistributionSite{
		EdgeRole: in.EdgeRole, SiteName: in.SiteName, CityName: optional(in.CityName), CountryCode: optional(in.CountryCode),
	}
}

func siteFromClient(in *peerclient.DistributionSite) *model.DistributionSite {
	if in == nil {
		return nil
	}
	return &model.DistributionSite{
		EdgeRole: in.EdgeRole, SiteName: in.SiteName, CityName: deref(in.CityName), CountryCode: deref(in.CountryCode),
	}
}

func siteToClient(in *model.DistributionSite) *peerclient.DistributionSite {
	if in == nil {
		return nil
	}
	return &peerclient.DistributionSite{
		EdgeRole: in.EdgeRole, SiteName: in.SiteName, CityName: optional(in.CityName), CountryCode: optional(in.CountryCode),
	}
}

// siteFromQuery is the report a status read's query carries, nil without a
// site_name: a caller that sends none, as a 1.1 peer or a caller not
// holding distribution, reports nothing.
func siteFromQuery(p peergen.GetPeerStatusParams) *model.DistributionSite {
	if p.SiteName == nil {
		return nil
	}
	return &model.DistributionSite{
		EdgeRole: p.EdgeRole != nil && *p.EdgeRole, SiteName: *p.SiteName,
		CityName: deref(p.CityName), CountryCode: deref(p.CountryCode),
	}
}

// siteToQuery puts report in a status read's query; nil sends none.
func siteToQuery(report *model.DistributionSite) *peerclient.GetPeerStatusParams {
	params := &peerclient.GetPeerStatusParams{}
	if report != nil {
		params.EdgeRole, params.SiteName = &report.EdgeRole, &report.SiteName
		params.CityName, params.CountryCode = optional(report.CityName), optional(report.CountryCode)
	}
	return params
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
