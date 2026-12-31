package item

import (
	"context"
	"net/http"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
)

// MsgEdgeReadOnly is the refusal of a client's write into a repository an
// edge keeps read-only. [I] JFrog's documentation says only that the other
// repositories are read-only, so the text, the 403 and reading every client
// write as refused are artifactweave's (decision 0023, "Edge role"; logged on
// #216 for the P19 capture).
const MsgEdgeReadOnly = "Repository '%s' is read-only on an edge: direct uploads go to " + artapi.EdgeUploadsRepository

// EdgeRefusal is the 403 an edge answers a client's write into c with.
func EdgeRefusal(c repo.Config) *format.RejectionError {
	return format.Rejectf(http.StatusForbidden, MsgEdgeReadOnly, c.Key)
}

// edgeExempt are the system repositories whose writes the server makes or
// gates itself: build info, which builds keep writing under DV-212, and the
// release bundles repository, whose format refuses client writes with its
// own answer and admits signing's and distribution's. The release bundle
// v2 storing repositories are exempt for the same reason, by package type
// and key (repo.Config.StoresBundlesV2), since each project has its own.
var edgeExempt = []string{accessapi.BuildInfoRepository, accessapi.ReleaseBundlesRepository}

// EdgeGate refuses, on an edge (Service.EdgeRole), a client's write into c
// before any content is stored or transaction opened: c is a local or
// federated repository other than artifactory-edge-uploads and the system
// repositories, the release bundle v2 storing repositories among them, and
// ctx carries neither the bundle-write marker (content distribution
// places, into any repository a bundle names) nor a federated
// member's change. A remote cache's writes (cached) pass: they are a Smart
// Remote's, since an edge refuses every other remote at use.
func (s *Service) EdgeGate(ctx context.Context, c repo.Config, cached bool) error {
	switch {
	case !s.EdgeRole || cached,
		c.Class != repo.Local && c.Class != repo.Federated,
		c.Key == artapi.EdgeUploadsRepository,
		c.StoresBundlesV2(),
		artifactevents.IsBundleWrite(ctx), artifactevents.IsRemote(ctx):
		return nil
	}
	for _, k := range edgeExempt {
		if strings.EqualFold(k, c.Key) {
			return nil
		}
	}
	return EdgeRefusal(c)
}
