package descriptor

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// applyOnEdge applies doc with the edge role in the settings. The binding's
// refusals of remote and federated repositories (repos.OnEdge) are
// repos's, tested there and through the configuration routes.
func applyOnEdge(t *testing.T, st applyStore, doc string, dryRun bool) error {
	t.Helper()
	p, err := Parse([]byte(doc), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	d := depsOf(t, st)
	d.Settings.EdgeRole = true
	_, err = Apply(context.Background(), d, p, now, dryRun)
	return err
}

// On an edge a descriptor may not delete artifactory-edge-uploads (403, a
// dry run too), and every patch that writes repositories creates the
// uploads repository again when it is absent. Without the role the key is
// an ordinary repository.
func TestUnitApplyOnEdge(t *testing.T) {
	ctx := context.Background()
	db := inmem.New()
	seedRepo(t, db, artifactsapi.EdgeUploads())
	for _, dry := range []bool{true, false} {
		err := applyOnEdge(t, db, "localRepositories:\n  "+artifactsapi.EdgeUploadsRepository+": null\n", dry)
		var ae *apierror.Error
		if !errors.As(err, &ae) || ae.Status != http.StatusForbidden || ae.Message != artifactsapi.MsgEdgeUploadsDelete {
			t.Fatalf("dry run %v: %v", dry, err)
		}
	}
	// Gone without the role, the repository comes back with the next
	// patch that writes repositories on the edge.
	if _, err := apply(t, db, "localRepositories:\n  "+artifactsapi.EdgeUploadsRepository+": null\n"); err != nil {
		t.Fatal(err)
	}
	if err := applyOnEdge(t, db, "localRepositories:\n  libs:\n    type: generic\n", false); err != nil {
		t.Fatal(err)
	}
	got, err := db.Repos().Get(ctx, artifactsapi.EdgeUploadsRepository)
	if err != nil || !artifactsapi.IsEdgeUploads(got) {
		t.Fatalf("recreated %+v %v", got, err)
	}
}

// A failed read of the uploads repository fails the patch, and a key held
// in another case is kept.
func TestUnitEnsureEdgeUploadsInPatch(t *testing.T) {
	ctx := context.Background()
	db := inmem.New()
	r := support.Repositories(db)
	broken := errors.New("broken")
	if err := ensureEdgeUploads(ctx, failingGet{r, broken}, true, 1); !errors.Is(err, broken) {
		t.Fatalf("a failed read: %v", err)
	}
	if err := ensureEdgeUploads(ctx, failingGet{r, kernel.ErrNotFound}, true, 1); err != nil {
		t.Fatal(err)
	}
	if err := ensureEdgeUploads(ctx, failingGet{r, kernel.ErrNotFound}, true, 1); err != nil {
		t.Fatalf("a conflicting create: %v", err)
	}
	for _, off := range []struct {
		edge  bool
		saved int
	}{{false, 1}, {true, 0}} {
		if err := ensureEdgeUploads(ctx, failingGet{r, broken}, off.edge, off.saved); err != nil {
			t.Fatalf("%+v read the repository: %v", off, err)
		}
	}
	if got, err := db.Repos().Get(ctx, artifactsapi.EdgeUploadsRepository); err != nil || got.Class != repo.Local {
		t.Fatalf("created %+v %v", got, err)
	}
}

type failingGet struct {
	artifactsapi.Repositories
	err error
}

func (f failingGet) Get(context.Context, string) (repo.Config, error) { return repo.Config{}, f.err }
