package releases

import (
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
)

// ManifestAnnotations returns the decision of a client's property change
// on a release bundle v2 version's signed statement, for the artifacts
// module's storage API.
func (m *Module) ManifestAnnotations() artifactsapi.ManifestAnnotations {
	return bundlev2.ManifestAnnotations{Store: m.deps.Store, Authority: m.authority()}
}
