package access

import (
	"context"
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/adapters/inmem"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

// TestUnitRemoveRepositoryForgetsTargets: the access module's part of a
// repository delete removes the key from permission targets whether or not
// the repository had a project binding, and leaves them alone when the
// delete found no repository (#2509).
func TestUnitRemoveRepositoryForgetsTargets(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name    string
		bound   bool
		removed accessapi.RemovedRepository
		want    int
	}{
		{"bound", true, accessapi.RemovedArtifacts, 0},
		{"unbound", false, accessapi.RemovedArtifacts, 0},
		{"release bundles", false, accessapi.RemovedReleaseBundles, 0},
		{"no repository", true, accessapi.RemovedNone, 1},
	} {
		st := inmem.New(memtx.New())
		if err := st.Permissions().Create(ctx, model.Permission{Name: "p", Resources: map[accessapi.ResourceType]model.Resource{
			accessapi.ResourceArtifact: {
				Actions: model.Grants{Users: map[string]accessapi.Actions{"bob": accessapi.ActionRead}},
				Targets: map[string]model.Target{"lib": {}},
			},
		}}); err != nil {
			t.Fatal(err)
		}
		if c.bound {
			if err := st.Projects().Create(ctx, model.Project{Key: "proj", DisplayName: "Proj"}); err != nil {
				t.Fatal(err)
			}
			if err := st.Projects().PutAssignment(ctx, model.RepositoryAssignment{RepoKey: "lib", ProjectKey: "proj"}); err != nil {
				t.Fatal(err)
			}
		}
		if err := ProjectsOf(st).RemoveRepository(ctx, "lib", c.removed); err != nil {
			t.Fatalf("%s: RemoveRepository = %v", c.name, err)
		}
		p, err := st.Permissions().Get(ctx, "p")
		if err != nil || len(p.Resources[accessapi.ResourceArtifact].Targets) != c.want {
			t.Errorf("%s: permission after the delete %+v, %v; want %d targets", c.name, p, err, c.want)
		}
		if _, err := st.Projects().Assignment(ctx, "lib"); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%s: the binding survived: %v", c.name, err)
		}
	}
}
