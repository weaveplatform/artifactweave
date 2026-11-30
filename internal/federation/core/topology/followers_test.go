package topology_test

import (
	"context"
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/topology"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// followerPeers are synthetic peers of which two are followers, one with
// a display name of its own.
func followerPeers() []model.Peer {
	all := synthetic()
	all[2].FollowerID = "zulu"  // never seen, no display name
	all[3].FollowerID = "alpha" // Edinburgh, rejected
	return all
}

// TestUnitFollowersAreJPDs: the followers are the JPDs that hold a
// follower id, ordered by it, with the status and URL Grid gives them; a
// follower without a display name is named by its follower id.
func TestUnitFollowersAreJPDs(t *testing.T) {
	svc := service(followerPeers())
	got, err := svc.Followers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].FollowerID != "alpha" || got[1].FollowerID != "zulu" {
		t.Fatalf("followers %+v", got)
	}
	if got[0].Name != "Edinburgh" || got[0].Status != api.JPDUnauthorized {
		t.Errorf("alpha %+v", got[0])
	}
	if got[1].Name != "zulu" || got[1].ID != "jfrt@d000-never" || got[1].URL != "https://d000.example" {
		t.Errorf("zulu %+v", got[1])
	}
	all, err := svc.JPDs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range all {
		if j.ID == got[1].ID && j != got[1] {
			t.Errorf("Grid and pfed disagree: %+v and %+v", j, got[1])
		}
	}

	one, err := svc.Follower(t.Context(), "zulu")
	if err != nil || one != got[1] {
		t.Errorf("Follower(zulu) = %+v, %v", one, err)
	}
	for _, id := range []string{"none", "jfrt@d000-never", localID, ""} {
		if _, err := svc.Follower(t.Context(), id); !errors.Is(err, topology.ErrNoFollower) ||
			!errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("Follower(%q): %v", id, err)
		}
	}
	if none, err := service(synthetic()).Followers(t.Context()); err != nil || len(none) != 0 {
		t.Errorf("no followers: %+v, %v", none, err)
	}
}

// TestUnitFollowerRefusals: the caller is refused before anything is read,
// and a store failure is the store's error.
func TestUnitFollowerRefusals(t *testing.T) {
	refused := service(followerPeers())
	refused.Authorize = func(context.Context) error { return kernel.ErrForbidden }
	if _, err := refused.Followers(t.Context()); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("Followers: %v", err)
	}
	if _, err := refused.Follower(t.Context(), "alpha"); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("Follower: %v", err)
	}
	unset := service(followerPeers())
	unset.Authorize = nil
	if _, err := unset.Followers(t.Context()); !errors.Is(err, kernel.ErrStore) {
		t.Errorf("without an authority: %v", err)
	}
	broken := service(nil)
	broken.Store = store{peers: peers{err: kernel.ErrStore}}
	if _, err := broken.Followers(t.Context()); !errors.Is(err, kernel.ErrStore) {
		t.Errorf("a store failure: %v", err)
	}
}
