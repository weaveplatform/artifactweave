package artifacts

import (
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/leadfile"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/pkgindex"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
)

// LeadFilesOver returns the LeadFiles binding over st, for the router,
// which may be assembled from a store without a module. It is the binding
// API().LeadFiles holds.
func LeadFilesOver(st Store, blobs format.Blobs, formats format.Registry) artifactsapi.LeadFiles {
	return leadfile.Resolver{
		Store: st, Blobs: blobs, Formats: formats, Kinds: ecosystem.LeadKindOf, Names: ecosystem.LeadNameOf,
		// The item service resolves the layout Maven's cleanup lead needs.
		Index: pkgindex.NewReader(st, formats, &item.Service{Store: st}),
	}
}
