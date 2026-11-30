package api_test

import (
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/api"
)

// TestUnitSiteStatusOf maps each JPD status to its site status as
// decision 0025 lists them; an unknown status reads Disconnected.
func TestUnitSiteStatusOf(t *testing.T) {
	for jpd, want := range map[api.JPDStatus]api.SiteStatus{
		api.JPDOnline:       api.SiteConnected,
		api.JPDPartial:      api.SitePartiallyConnected,
		api.JPDOffline:      api.SiteDisconnected,
		api.JPDUnauthorized: api.SiteDisconnected,
		"BOGUS":             api.SiteDisconnected,
	} {
		if got := api.SiteStatusOf(jpd); got != want {
			t.Errorf("SiteStatusOf(%s) = %s, want %s", jpd, got, want)
		}
	}
}
