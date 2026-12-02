package config

import (
	"errors"
	"strings"
	"testing"

	fedapi "github.com/weaveplatform/artifactweave/internal/federation/api"
)

// The distribution section defaults to no edge role and nothing reported
// but the instance id, takes each key from the file, the environment and a
// flag in that order of precedence, keeps the country code in upper case,
// and refuses an unknown key, an unassigned country code or an over-long
// name, naming the key.
func TestUnitDistribution(t *testing.T) {
	if got := Default().DistributionSite(); got != (fedapi.DistributionSite{}) {
		t.Fatalf("default %+v", got)
	}
	file := writeFile(t, "distribution:\n  edge_role: true\n  site_name: edge-file\n  city_name: Lisbon\n  country_code: pt\n")
	cfg, err := Load(LoadOptions{File: file})
	want := fedapi.DistributionSite{EdgeRole: true, SiteName: "edge-file", CityName: "Lisbon", CountryCode: "PT"}
	if err != nil || cfg.DistributionSite() != want || cfg.Distribution.CountryCode != "PT" {
		t.Fatalf("file: %+v %v", cfg.Distribution, err)
	}
	env := envOf(map[string]string{
		"ARTIFACTWEAVE_DISTRIBUTION_EDGE_ROLE":    "false",
		"ARTIFACTWEAVE_DISTRIBUTION_SITE_NAME":    "edge-env",
		"ARTIFACTWEAVE_DISTRIBUTION_CITY_NAME":    "Porto",
		"ARTIFACTWEAVE_DISTRIBUTION_COUNTRY_CODE": "es",
	})
	cfg, err = Load(LoadOptions{File: file, Env: env})
	want = fedapi.DistributionSite{SiteName: "edge-env", CityName: "Porto", CountryCode: "ES"}
	if err != nil || cfg.DistributionSite() != want {
		t.Fatalf("env: %+v %v", cfg.Distribution, err)
	}
	cfg, err = Load(LoadOptions{File: file, Env: env, Flags: map[string]string{
		"distribution.edge_role": "true", "distribution.site_name": "edge-flag",
		"distribution.city_name": "Faro", "distribution.country_code": "PT",
	}})
	want = fedapi.DistributionSite{EdgeRole: true, SiteName: "edge-flag", CityName: "Faro", CountryCode: "PT"}
	if err != nil || cfg.DistributionSite() != want {
		t.Fatalf("flags: %+v %v", cfg.Distribution, err)
	}

	long := strings.Repeat("x", fedapi.MaxSiteField+1)
	for key, bad := range map[string]string{
		"distribution.country_code": "UK",
		"distribution.site_name":    long,
		"distribution.city_name":    long,
	} {
		_, err := Load(LoadOptions{Flags: map[string]string{key: bad}})
		if !errors.Is(err, ErrInvalidValue) || !strings.Contains(err.Error(), key) {
			t.Errorf("%s=%.8q: %v", key, bad, err)
		}
	}
	if _, err := Load(LoadOptions{Flags: map[string]string{"distribution.edge_role": "yes"}}); !errors.Is(err, ErrInvalidValue) {
		t.Errorf("a non-boolean edge role: %v", err)
	}
	if _, err := Load(LoadOptions{Flags: map[string]string{"distribution.import_dir": "/x"}}); !errors.Is(err, ErrUnknownKey) ||
		!strings.Contains(err.Error(), "distribution.import_dir") {
		t.Errorf("an unknown distribution key from a flag: %v", err)
	}
	if _, err := Load(LoadOptions{File: writeFile(t, "distribution:\n  edge: true\n")}); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("an unknown distribution key in the file: %v", err)
	}
}
