package releasebundles

import (
	"context"
	"net/http"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/generic"
)

// Serves reports whether t is the release bundles storing type.
func Serves(t repo.PackageType) bool { return t == repo.ReleaseBundles }

// Message is the refusal of a client's folder create, property change or
// delete. [I] 7.161.26's answer to these is not traced (decision 0023,
// "Storing repository and search").
const Message = "Release bundle repositories accept content only from release bundle signing and distribution"

// Refusal is the answer to a client's folder create, property change or
// delete.
func Refusal() *format.RejectionError {
	return format.Rejectf(http.StatusForbidden, "%s", Message)
}

// deployRefusal is the answer to a client's deploy into c, a checksum
// deploy, a sidecar and a folder create included.
//
// In a v2 storing repository it is the captured 400 (item.StoringDeploy).
// Everywhere else it is 7.161.26's:
// UploadServiceUtils.getTargetRepository finds only local and federated
// repositories, a release bundles repository is neither, so
// UploadServiceImpl.sendInvalidTargetRepositoryError answers 404 before
// anything else is looked at.
func deployRefusal(c repo.Config) *format.RejectionError {
	if c.StoresBundlesV2() {
		return format.Rejectf(http.StatusBadRequest, "%s", item.StoringDeploy)
	}
	return format.Rejectf(http.StatusNotFound, "Could not find a local repository named %s to deploy to.", c.Key)
}

// writeRefusal is the answer to a client's file write w into c: a copy or
// move landing gets item.Service.Transfer's 400, with the text that check
// gives for c, every other write the deploy's answer.
func writeRefusal(c repo.Config, w format.Write) *format.RejectionError {
	if w.Op == format.OpCopy || w.Op == format.OpMove {
		if c.StoresBundlesV2() {
			return format.Rejectf(http.StatusBadRequest, "%s", item.StoringTransfer)
		}
		return format.Rejectf(http.StatusBadRequest, "%s", item.ReleaseBundlesTransfer)
	}
	return deployRefusal(c)
}

// Handler is the releasebundles format: generic content that only the
// releases module writes. It keeps no package index. A v2 storing
// repository (repo.Config.StoresBundlesV2) and every other releasebundles
// repository refuse the same client requests with different answers: the
// first with those captured from JFrog 7.x against release-bundles-v2, the
// second with v1's.
type Handler struct {
	generic.Handler
}

// placed reports whether ctx is a write the format lets through: one that
// artifacts/api.BundleItems makes for the releases module, or a federated
// member's change, which that member admitted. The federated apply asks
// only Deleting of all these hooks, since a delete is the one change it
// repeats through the client's path; without the second test a bundle
// removed on one member would stall that repository's stream on every
// other.
func placed(ctx context.Context) bool {
	return artifactevents.IsBundleWrite(ctx) || artifactevents.IsRemote(ctx)
}

// Admit refuses every file write but the releases module's. Those then
// meet the policy every repository applies (blackout and the include and
// exclude patterns), as an ordinary local write does.
func (h Handler) Admit(
	ctx context.Context,
	env format.Env,
	c repo.Config,
	w format.Write,
) (format.Write, error) {
	if !placed(ctx) {
		return w, writeRefusal(c, w)
	}
	return h.Handler.Admit(ctx, env, c, w) //nolint:wrapcheck // the generic policy's RejectionError
}

// AdmitFolder refuses a client's folder create, as Admit refuses a file:
// 7.x's deploy looks the repository up before it tells a folder from a
// file (UploadServiceImpl.validateRequestAndUpload), so the answer is the
// deploy's. That a v2 storing repository answers a folder create as it
// answers a deploy is [I]: only the deploy was captured.
func (Handler) AdmitFolder(ctx context.Context, _ format.Env, c repo.Config, _ string) error {
	if !placed(ctx) {
		return deployRefusal(c)
	}
	return nil
}

// AdmitAnnotation refuses a client's property change: the properties API,
// AQL properties.update and a folder create's matrix parameters. A bundle
// write sets the file's properties with its deploy, which Admit sees.
//
// One path is open: the signed statement of a release bundle v2 version,
// to the storage API's property routes, where the releases module decides
// (env.ManifestAnnotation; research 47, "Clients").
//
// In a v2 storing repository the answer is the captured one of a property
// set, for a property delete and an AQL update too [I].
func (Handler) AdmitAnnotation(
	ctx context.Context,
	env format.Env,
	c repo.Config,
	it model.Item,
	_ format.Annotation,
) error {
	switch {
	case placed(ctx):
		return nil
	case c.StoresBundlesV2():
		// The one place a client's annotation of a v2 storing repository
		// is decided. A version's signed statement is open to a caller the
		// releases module lets annotate the bundle, when the service that
		// asks carries that module's port, which only the storage API's
		// property routes do. Every other path, and every other road to
		// this one, is refused.
		if name, version, ok := artapi.ManifestOf(c.Key, it.FullPath()); ok && !it.Folder && env.ManifestAnnotation != nil {
			return env.ManifestAnnotation(ctx, c.Key, name, version) //nolint:wrapcheck // the releases module's answer, as it is
		}
		return format.Rejectf(http.StatusBadRequest, "%s", item.StoringProperty)
	default:
		return Refusal()
	}
}

// Deleting refuses a client's delete of a file, and so a move out of the
// repository, inside the delete's transaction and before anything is
// removed. A v2 storing repository's delete is refused earlier and whole,
// by item.Service.StoringGate; this is the same answer for a delete that
// reaches a file by another road.
func (Handler) Deleting(ctx context.Context, _ format.Env, c repo.Config, it model.Item) error {
	switch {
	case placed(ctx):
		return nil
	case c.StoresBundlesV2():
		return item.StoringDeleteRefusal(c, it.FullPath()) //nolint:wrapcheck // a RejectionError is the answer
	default:
		return Refusal()
	}
}
