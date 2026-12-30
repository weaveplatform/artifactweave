package artifacts

import (
	"context"
	"errors"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/build"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
)

// errNoBuildCaller is a BuildSubject asked without the caller's
// permissions: a fault of the caller's wiring, which must never read as a
// build that does not exist.
var errNoBuildCaller = errors.New("artifacts: a build subject needs the caller's permissions in the context")

// buildSubjects is BuildSubjects over the store: the build service finds
// the run, and files reads its document as an evidence subject.
type buildSubjects struct {
	store Store
	files artifactsapi.EvidenceFiles
}

// BuildSubjectsOver returns the BuildSubjects binding over st, for the
// router, which may be assembled from a store without a module. files is
// the EvidenceFiles binding over the same store. It is the binding
// API().BuildSubjects holds.
func BuildSubjectsOver(st Store, files artifactsapi.EvidenceFiles) artifactsapi.BuildSubjects {
	return buildSubjects{store: st, files: files}
}

func (b buildSubjects) BuildSubject(
	ctx context.Context, project, name, number, started string,
) (artifactsapi.EvidenceSubject, error) {
	d, ok := accessapi.DeciderFrom(ctx)
	if !ok {
		return artifactsapi.EvidenceSubject{}, errNoBuildCaller
	}
	svc := build.Service{Store: b.store}
	repoKey, path, err := svc.DocumentOf(ctx, project, name, number, started, func(repoKey, path string) bool {
		// A build-info repository is local, and a run is judged in the
		// build section of a permission, as the Builds API judges it.
		return d.Allows(accessapi.ResourceBuild, accessapi.Repo{Key: repoKey, Class: string(repo.Local)}, path, accessapi.ActionRead)
	})
	if err != nil {
		return artifactsapi.EvidenceSubject{}, err //nolint:wrapcheck // the build service names the run
	}
	return b.files.Subject(ctx, repoKey, path) //nolint:wrapcheck // the files binding names the item
}

func (buildSubjects) BuildRepository(project string) string {
	return model.BuildInfoRepo(build.ProjectKey(project))
}
