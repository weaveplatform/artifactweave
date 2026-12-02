package api

import (
	"context"
	"slices"
	"time"
)

// DistributionSite is what an instance reports about itself on peer
// protocol 1.2 to the instances it is paired with for distribution: its own
// distribution.edge_role, site_name, city_name and country_code settings
// (decision 0023, "Edge role"). The edge's own configuration is the
// authority; a source records the report and never sets it.
type DistributionSite struct {
	EdgeRole bool
	// SiteName is distribution.site_name, the instance id when the setting
	// is empty.
	SiteName string
	CityName string
	// CountryCode is an ISO 3166-1 alpha-2 code in upper case, or "".
	CountryCode string
}

// MaxSiteField bounds a reported site or city name. The peer spec states
// the same bound, and a receiver refuses a longer report.
const MaxSiteField = 255

// Valid reports whether s is a report a receiver records: a site name of 1
// to MaxSiteField bytes, a city of at most MaxSiteField and an assigned
// country code or none.
func (s DistributionSite) Valid() bool {
	return s.SiteName != "" && len(s.SiteName) <= MaxSiteField && len(s.CityName) <= MaxSiteField &&
		(s.CountryCode == "" || ValidCountryCode(s.CountryCode))
}

// DistributionPeer is one instance distribution can reach, or this
// instance itself, with what it last reported (DistributionSite) and, for
// a peer, its status as the JPD views derive it.
type DistributionPeer struct {
	InstanceID  string
	SiteName    string
	CityName    string
	CountryCode string
	EdgeRole    bool
	Status      JPDStatus
	// LastSeen is when the peer last answered a verified status read, zero
	// when it never has and for Self.
	LastSeen time.Time
}

// DistributionPeers lists the edges distribution and key propagation send
// to (decision 0023). An edge is a peer paired for distribution whose last
// report says edge_role true; unpairing or revoking distribution removes it.
type DistributionPeers interface {
	// Edges returns every edge ordered by instance id.
	Edges(ctx context.Context) ([]DistributionPeer, error)
	// Edge returns one edge; kernel.ErrNotFound when instanceID is not one.
	Edge(ctx context.Context, instanceID string) (DistributionPeer, error)
	// Self is this instance's own report, ONLINE, for a distribution's
	// include_source_artifactory.
	Self(ctx context.Context) (DistributionPeer, error)
}

// ValidCountryCode reports whether code is an officially assigned ISO
// 3166-1 alpha-2 code, in upper case.
func ValidCountryCode(code string) bool {
	_, ok := slices.BinarySearch(countryCodes, code)
	return ok
}

// countryCodes are the 249 officially assigned ISO 3166-1 alpha-2 codes,
// sorted for ValidCountryCode's search. Exceptionally reserved and
// user-assigned codes (EU, UK, XK and the like) are left out, so a typo
// such as UK for GB refuses start rather than leaving the edge unmatched
// by every rule that names GB.
var countryCodes = []string{
	"AD", "AE", "AF", "AG", "AI", "AL", "AM", "AO", "AQ", "AR", "AS", "AT", "AU", "AW", "AX", "AZ",
	"BA", "BB", "BD", "BE", "BF", "BG", "BH", "BI", "BJ", "BL", "BM", "BN", "BO", "BQ", "BR", "BS",
	"BT", "BV", "BW", "BY", "BZ",
	"CA", "CC", "CD", "CF", "CG", "CH", "CI", "CK", "CL", "CM", "CN", "CO", "CR", "CU", "CV", "CW",
	"CX", "CY", "CZ",
	"DE", "DJ", "DK", "DM", "DO", "DZ",
	"EC", "EE", "EG", "EH", "ER", "ES", "ET",
	"FI", "FJ", "FK", "FM", "FO", "FR",
	"GA", "GB", "GD", "GE", "GF", "GG", "GH", "GI", "GL", "GM", "GN", "GP", "GQ", "GR", "GS", "GT",
	"GU", "GW", "GY",
	"HK", "HM", "HN", "HR", "HT", "HU",
	"ID", "IE", "IL", "IM", "IN", "IO", "IQ", "IR", "IS", "IT",
	"JE", "JM", "JO", "JP",
	"KE", "KG", "KH", "KI", "KM", "KN", "KP", "KR", "KW", "KY", "KZ",
	"LA", "LB", "LC", "LI", "LK", "LR", "LS", "LT", "LU", "LV", "LY",
	"MA", "MC", "MD", "ME", "MF", "MG", "MH", "MK", "ML", "MM", "MN", "MO", "MP", "MQ", "MR", "MS",
	"MT", "MU", "MV", "MW", "MX", "MY", "MZ",
	"NA", "NC", "NE", "NF", "NG", "NI", "NL", "NO", "NP", "NR", "NU", "NZ",
	"OM",
	"PA", "PE", "PF", "PG", "PH", "PK", "PL", "PM", "PN", "PR", "PS", "PT", "PW", "PY",
	"QA",
	"RE", "RO", "RS", "RU", "RW",
	"SA", "SB", "SC", "SD", "SE", "SG", "SH", "SI", "SJ", "SK", "SL", "SM", "SN", "SO", "SR", "SS",
	"ST", "SV", "SX", "SY", "SZ",
	"TC", "TD", "TF", "TG", "TH", "TJ", "TK", "TL", "TM", "TN", "TO", "TR", "TT", "TV", "TW", "TZ",
	"UA", "UG", "UM", "US", "UY", "UZ",
	"VA", "VC", "VE", "VG", "VI", "VN", "VU",
	"WF", "WS",
	"YE", "YT",
	"ZA", "ZM", "ZW",
}
