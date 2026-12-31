package item

import (
	"context"
	"net/http"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
)

// The answers of a release bundle v2 storing repository
// (repo.Config.StoresBundlesV2) to a client's change, each a 400. They were
// captured from JFrog 7.x against release-bundles-v2 (research 47,
// "Snapshot and storing repository"), and are not v1's: release-bundles
// keeps the answers traced to 7.161.26's code (ReleaseBundlesTransfer and
// the releasebundles format's). Both are right for their repository.
const (
	// StoringDeploy answers a deploy, a checksum deploy and a folder create.
	StoringDeploy = "org.artifactory.exception.CancelException: " +
		"Forbidden to deploy artifacts to Release Bundles repository"
	// StoringProperty answers a property set, a property delete and an AQL
	// property update.
	StoringProperty = "Forbidden to create properties in Release Bundles repository"
	// StoringTransfer answers a copy or move from or to the repository, in
	// the copy and move report.
	StoringTransfer = "Forbidden to copy/move artifacts from/to Release Bundles repository"
	// storingDelete answers a delete; both verbs take the repository key, a
	// slash and the path asked for.
	storingDelete = "Undeploy of path: '%[1]s' was canceled: " +
		"Forbidden to delete artifacts from Release Bundles repository %[1]s"
)

// StoringDeleteRefusal is the answer to a client's delete of p in c, a v2
// storing repository. The captured text names the path twice; that it is
// the repository key, a slash and the path of the request is [I].
func StoringDeleteRefusal(c repo.Config, p string) *format.RejectionError {
	return format.Rejectf(http.StatusBadRequest, storingDelete, c.Key+"/"+strings.Trim(p, "/"))
}

// StoringGate refuses a client's delete in c, a v2 storing repository,
// before any item is read: a file, a folder with content and an empty
// folder get the same answer, which a refusal made item by item (the
// format's Deleting) would not give a folder that holds no file. A bundle
// write and a federated member's change pass, as the format lets them
// through: the releases module deletes a version's files with the first,
// and without the second a version removed on one member would stall the
// repository's stream on every other.
func (*Service) StoringGate(ctx context.Context, c repo.Config, cached bool, p string) error {
	if cached || !c.StoresBundlesV2() || artifactevents.IsBundleWrite(ctx) || artifactevents.IsRemote(ctx) {
		return nil
	}
	return StoringDeleteRefusal(c, p)
}
