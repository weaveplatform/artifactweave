package evidencehttp

import (
	"context"
	"encoding/base64"

	"github.com/weaveplatform/artifactweave/internal/evidence/core/attest"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/service"
	evidencegen "github.com/weaveplatform/artifactweave/internal/platform/gen/evidence"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// PrepareEvidence answers POST evidence/prepare: the statement a client
// signs to create evidence, and the route to post the signed envelope to.
// Nothing is stored.
func (a EvidenceAPI) PrepareEvidence(
	ctx context.Context, req evidencegen.PrepareEvidenceRequestObject,
) (evidencegen.PrepareEvidenceResponseObject, error) {
	if a.Service == nil {
		return nil, apierror.ErrNotImplemented
	}
	// The generated enum is not checked by the binder: any other value
	// would silently mean false.
	pae, err := boolText(string(httpkit.Deref(req.Params.IncludePae)), "include_pae")
	if err != nil {
		return nil, err
	}
	body, subject := req.Body, req.Body.Subject
	in := service.PrepareRequest{
		SubjectType: string(subject.SubjectType), SubjectSHA256: httpkit.Deref(subject.SubjectSha256),
		RepoPath:    httpkit.Deref(subject.RepoPath),
		PackageRepo: httpkit.Deref(subject.PackageRepo), PackageName: httpkit.Deref(subject.PackageName),
		PackageVersion: httpkit.Deref(subject.PackageVersion),
		BuildName:      httpkit.Deref(subject.BuildName), BuildNumber: httpkit.Deref(subject.BuildNumber),
		BuildTimestamp: httpkit.Deref(subject.BuildTimestamp), ProjectKey: httpkit.Deref(body.ProjectKey),
		EntityType: httpkit.Deref(subject.EntityType), EntityID: httpkit.Deref(subject.EntityId),
		EntityRepo: httpkit.Deref(body.EntityRepo), ApplicationKey: httpkit.Deref(body.ApplicationKey),
		ReleaseBundleName:    httpkit.Deref(subject.ReleaseBundleName),
		ReleaseBundleVersion: httpkit.Deref(subject.ReleaseBundleVersion),
		PredicateType:        body.PredicateType, Predicate: body.Predicate,
		Markdown: httpkit.Deref(body.Markdown), ProviderID: httpkit.Deref(body.ProviderId),
	}
	for _, at := range httpkit.Deref(body.Attachments) {
		in.Attachments = append(in.Attachments, service.PrepareAttachment{
			Repository: at.Repository, Path: at.Path, SHA256: httpkit.Deref(at.Sha256),
		})
	}
	prepared, err := a.Service.Prepare(ctx, in)
	if err != nil {
		return nil, err //nolint:wrapcheck // the service's refusal carries its status
	}
	out := evidencegen.PrepareEvidence200JSONResponse{
		PostUrl: &prepared.PostURL, DssePayload: &prepared.Payload, DssePayloadType: httpkit.PtrTo(attest.PayloadType),
	}
	if len(prepared.Attachments) > 0 {
		list := make([]evidencegen.AttachmentInput, 0, len(prepared.Attachments))
		for _, at := range prepared.Attachments {
			list = append(list, evidencegen.AttachmentInput{Repository: at.Repository, Path: at.Path, Sha256: &at.SHA256})
		}
		out.Attachments = &list
	}
	if pae {
		out.PreAuthenticationEncoding = httpkit.PtrTo(base64.StdEncoding.EncodeToString(attest.PAE(attest.PayloadType, prepared.Payload)))
	}
	return out, nil
}

// boolText reads a query parameter the generated server hands over as
// text, false when absent.
func boolText(v, name string) (bool, error) {
	switch v {
	case "", "false":
		return false, nil
	case "true":
		return true, nil
	default:
		return false, httpkit.BadRequestf("%s is not a boolean", name)
	}
}
