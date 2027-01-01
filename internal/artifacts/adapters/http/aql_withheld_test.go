package artifactshttp

import (
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitNestingHidesWithheldItemsFromAdministrators: a related row that
// reaches an item of a repository whose files no one may read renders
// without it for an administrator too, whose rows are otherwise unfiltered.
func TestUnitNestingHidesWithheldItemsFromAdministrators(t *testing.T) {
	admin := kernel.Principal{Name: "admin", Admin: true}
	configs := map[string]repo.Config{"alpha": {Key: "alpha"}, "beta": {Key: "beta", Class: repo.Remote}}
	n, err := nesting(t.Context(), nil, admin, configs, time.Now())
	if err != nil || n.ItemVisible != nil {
		t.Fatalf("an administrator's rows are filtered with nothing withheld: %v", err)
	}
	configs["beta"] = repo.Config{Key: "beta", Class: repo.Remote, Withheld: true}
	if n, err = nesting(t.Context(), nil, admin, configs, time.Now()); err != nil || n.ItemVisible == nil {
		t.Fatalf("nothing filters the withheld items: %v", err)
	}
	if !n.ItemVisible(model.Item{RepoKey: "alpha"}) || n.ItemVisible(model.Item{RepoKey: "beta", Cached: true}) {
		t.Error("the wrong repository's items are hidden")
	}
}
