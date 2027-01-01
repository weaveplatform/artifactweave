package access

import (
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/identitysync"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
)

// IdentityApplierOf returns the IdentityApplier binding over st and the
// repositories a deleted project leaves (nil without any): the applier of
// access/core/identitysync, which joins the caller's transaction
// and reports nothing it writes to the store's IdentityFeed. The feed itself
// is bound on the composite store (SetIdentityFeed), whose root transactions
// the publisher of the same package surrounds.
func IdentityApplierOf(st port.Store, repositories artifactsapi.Repositories) accessapi.IdentityApplier {
	return identitysync.Applier{Store: st, Repositories: repositories}
}
