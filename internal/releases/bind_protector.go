package releases

import (
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/lifecycle"
)

// Protector returns what tells the artifacts module which files a
// promotion of a release bundle v2 version holds, for its item services to
// ask before they remove or replace a file. Nil, and a nil interface,
// without Deps.BundleItems: the answer reads the file at the path, and a
// module that cannot place a file has promoted none.
func (m *Module) Protector() artifactsapi.ItemProtector {
	if m == nil || m.deps.BundleItems == nil {
		return nil
	}
	return lifecycle.Protector{Store: m.deps.Store, Items: m.deps.BundleItems}
}
