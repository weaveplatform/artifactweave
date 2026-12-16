package releasebundles

import (
	"context"
	"net/http"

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

// deployRefusal is 7.161.26's answer to a client's deploy into key, a
// checksum deploy and a sidecar included: UploadServiceUtils.getTargetRepository
// finds only local and federated repositories, a release bundles repository
// is neither, so UploadServiceImpl.sendInvalidTargetRepositoryError answers
// 404 before anything else is looked at.
func deployRefusal(key string) *format.RejectionError {
	return format.Rejectf(http.StatusNotFound, "Could not find a local repository named %s to deploy to.", key)
}

// writeRefusal is the answer to a client's file write w into c: a copy or
// move landing gets item.Service.Transfer's 400, every other write the
// deploy's 404.
func writeRefusal(c repo.Config, w format.Write) *format.RejectionError {
	if w.Op == format.OpCopy || w.Op == format.OpMove {
		return format.Rejectf(http.StatusBadRequest, "%s", item.ReleaseBundlesTransfer)
	}
	return deployRefusal(c.Key)
}

// Handler is the releasebundles format: generic content that only signing
// and distribution write. It keeps no package index.
type Handler struct {
	generic.Handler
}

// placed reports whether ctx is a write the format lets through: one that
// artifacts/api.BundleItems makes for signing or distribution, or a
// federated member's change, which that member admitted. The federated
// apply asks only Deleting of all these hooks, since a delete is the one
// change it repeats through the client's path; without the second test a
// bundle removed on one member would stall that repository's stream on
// every other.
func placed(ctx context.Context) bool {
	return artifactevents.IsBundleWrite(ctx) || artifactevents.IsRemote(ctx)
}

// Admit refuses every file write but signing's and distribution's. Those
// then meet the policy every repository applies (blackout and the include
// and exclude patterns), as an ordinary local write does.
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
// deploy's.
func (Handler) AdmitFolder(ctx context.Context, _ format.Env, c repo.Config, _ string) error {
	if !placed(ctx) {
		return deployRefusal(c.Key)
	}
	return nil
}

// AdmitAnnotation refuses a client's property change: the properties API,
// AQL properties.update and a folder create's matrix parameters. A bundle
// write sets the file's properties with its deploy, which Admit sees.
func (Handler) AdmitAnnotation(
	ctx context.Context,
	_ format.Env,
	_ repo.Config,
	_ model.Item,
	_ format.Annotation,
) error {
	if !placed(ctx) {
		return Refusal()
	}
	return nil
}

// Deleting refuses a client's delete of a file, and so a move out of the
// repository, inside the delete's transaction and before anything is
// removed.
func (Handler) Deleting(ctx context.Context, _ format.Env, _ repo.Config, _ model.Item) error {
	if !placed(ctx) {
		return Refusal()
	}
	return nil
}
