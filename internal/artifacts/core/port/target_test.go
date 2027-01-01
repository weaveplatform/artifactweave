package port

import (
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// TestUnitTargetCarriesWithheld: the permission target of a configuration
// says what the configuration says about its stored items.
func TestUnitTargetCarriesWithheld(t *testing.T) {
	c := repo.Config{Key: "beta-npm", Class: repo.Remote}
	if got, want := Target(c), (accessapi.Repo{Key: "beta-npm", Class: "remote"}); got != want {
		t.Errorf("target %+v, want %+v", got, want)
	}
	c.Withheld = true
	if !Target(c).Withheld {
		t.Error("the target of a withheld repository is not withheld")
	}
}

// TestUnitWithheldIsNoSettingsChange: a share that goes away or comes back
// while a read is in flight is no edit of the remote, so the read is
// refused by the share check (403) and not superseded (503).
func TestUnitWithheldIsNoSettingsChange(t *testing.T) {
	before := repo.Config{Key: "beta-npm", Class: repo.Remote, UpstreamRepoKey: "alpha-npm"}
	after := before
	after.Withheld = true
	if RemotePolicyChanged(before, after) || RemoteConfigChanged(before, after) {
		t.Error("a share's loss reads as a configuration change")
	}
	after.UpstreamRepoKey = "alpha-two"
	if !RemotePolicyChanged(before, after) || !RemoteConfigChanged(before, after) {
		t.Error("another upstream repository is no configuration change")
	}
}
