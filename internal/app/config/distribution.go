package config

import (
	"fmt"
	"path/filepath"
	"strings"

	fedapi "github.com/weaveplatform/artifactweave/internal/federation/api"
)

// Distribution is what this instance reports of itself to the instances
// it is paired with for distribution (decision 0023, "Edge role"), and
// where release bundle archives are imported from. The edge's own
// configuration is the authority: no source can set these.
type Distribution struct {
	// EdgeRole makes this instance an edge.
	EdgeRole bool `yaml:"edge_role"`
	// SiteName is the site name distribution rules match; empty reports
	// this instance's id, resolved from its identity at start.
	SiteName string `yaml:"site_name"`
	CityName string `yaml:"city_name"`
	// CountryCode is an ISO 3166-1 alpha-2 code, kept in upper case.
	CountryCode string `yaml:"country_code"`
	// ImportDir is the release bundle import directory, the only place an
	// import reads an archive from (decision 0023); empty means
	// <data_dir>/import (DistributionImportDir).
	ImportDir string `yaml:"import_dir"`
}

// setDistribution assigns one key under distribution; sub is the key
// without that prefix. edge_role is a boolKeys key.
func setDistribution(d *Distribution, sub, key, value string) error {
	switch sub {
	case "site_name":
		d.SiteName = value
	case "city_name":
		d.CityName = value
	case "country_code":
		d.CountryCode = value
	case "import_dir":
		d.ImportDir = value
	default:
		return fmt.Errorf("%w: %q", ErrUnknownKey, key)
	}
	return nil
}

// normalize stores the country code in upper case, as edges report it and
// rules match it, whatever case the file, the environment or a flag gave.
func (d *Distribution) normalize() { d.CountryCode = strings.ToUpper(d.CountryCode) }

func (d Distribution) validate() []error {
	var errs []error
	if d.CountryCode != "" && !fedapi.ValidCountryCode(d.CountryCode) {
		errs = append(errs, fmt.Errorf("%w: distribution.country_code %q is not an ISO 3166-1 alpha-2 code",
			ErrInvalidValue, d.CountryCode))
	}
	// A peer refuses a longer name in the report, so it would never pair.
	if len(d.SiteName) > fedapi.MaxSiteField {
		errs = append(errs, fmt.Errorf("%w: distribution.site_name is longer than %d bytes",
			ErrInvalidValue, fedapi.MaxSiteField))
	}
	if len(d.CityName) > fedapi.MaxSiteField {
		errs = append(errs, fmt.Errorf("%w: distribution.city_name is longer than %d bytes",
			ErrInvalidValue, fedapi.MaxSiteField))
	}
	return errs
}

// DistributionImportDir is distribution.import_dir, or the import
// directory under data_dir when it is unset. The default is resolved here
// rather than in Default, so a data_dir given after the file still moves
// it.
func (c Config) DistributionImportDir() string {
	if c.Distribution.ImportDir != "" {
		return c.Distribution.ImportDir
	}
	return filepath.Join(c.DataDir, "import")
}

// DistributionExportDir is where release bundle exports are written,
// <data_dir>/export/release_bundles [I]: Distribution documents an export
// directory without naming it, so no key sets it.
func (c Config) DistributionExportDir() string {
	return filepath.Join(c.DataDir, "export", "release_bundles")
}

// DistributionSite is the report the federation module sends: these
// settings with the country code in upper case.
func (c Config) DistributionSite() fedapi.DistributionSite {
	return fedapi.DistributionSite{
		EdgeRole: c.Distribution.EdgeRole, SiteName: c.Distribution.SiteName,
		CityName: c.Distribution.CityName, CountryCode: strings.ToUpper(c.Distribution.CountryCode),
	}
}
