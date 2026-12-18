package releaseshttp

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	distributiongen "github.com/weaveplatform/artifactweave/internal/platform/gen/distribution"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// bundlesPath is the release bundle v1 collection, which the lists' next
// links name.
const bundlesPath = "/distribution/api/v1/release_bundle"

// KeepsSearchQuery reports whether r is a release bundle list or a page of
// the retention report or audit, whose raw query the router keeps
// (httpkit.RawSearchQuery) so the next link repeats every parameter the
// client sent.
func KeepsSearchQuery(r *http.Request) bool {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == retentionReportPath,
		r.Method == http.MethodGet && r.URL.Path == retentionAuditPath:
		return true
	case r.Method != http.MethodGet:
		return false
	}
	rest, ok := strings.CutPrefix(r.URL.Path, bundlesPath)
	return ok && (rest == "" || strings.Count(rest, "/") == 1 && len(rest) > 1)
}

func (s DistributionAPI) bundles(ctx context.Context) (*bundlev1.Service, error) {
	if s.Bundles == nil {
		return nil, apierror.ErrNotImplemented
	}
	// Every version operation is an administrator's: decision 0023 names no
	// other permission for local bundle administration (baseline rule 10).
	if err := adminOnly(ctx); err != nil {
		return nil, err
	}
	return s.Bundles, nil
}

// contentOf is the service's view of a create or update body.
func contentOf(body distributiongen.ReleaseBundleCreation) (bundlev1.Content, error) {
	c := bundlev1.Content{
		ProjectKey:          httpkit.Deref(body.Spec.ProjectKey),
		SigningKeyAlias:     httpkit.Deref(body.SigningKeyAlias),
		Description:         httpkit.Deref(body.Description),
		StoringRepository:   httpkit.Deref(body.StoringRepository),
		SourceArtifactoryID: httpkit.Deref(body.Spec.SourceArtifactoryId),
		DryRun:              httpkit.Deref(body.DryRun),
	}
	if n := body.ReleaseNotes; n != nil {
		syntax := distributiongen.ReleaseBundleCreationReleaseNotesSyntax("plain_text")
		if n.Syntax != nil {
			syntax = *n.Syntax
		}
		if !syntax.Valid() {
			return c, httpkit.BadRequestf("release_notes.syntax %q is not markdown, asciidoc or plain_text", syntax)
		}
		c.Notes = model.ReleaseNotes{Syntax: string(syntax), Content: n.Content}
	}
	c.Spec.ExcludePropsPatterns = httpkit.DerefSlice(body.Spec.ExcludePropsPatterns)
	for _, q := range body.Spec.Queries {
		bq := model.BundleQuery{
			Name: httpkit.Deref(q.QueryName), AQL: q.Aql,
			ExcludePropsPatterns: httpkit.DerefSlice(q.ExcludePropsPatterns),
		}
		for _, m := range httpkit.Deref(q.Mappings) {
			bq.Mappings = append(bq.Mappings, model.PathMapping{Input: m.Input, Output: m.Output})
		}
		for _, p := range httpkit.Deref(q.AddedProps) {
			bq.AddedProps = append(bq.AddedProps, model.PropertyValues{Key: p.Key, Values: httpkit.DerefSlice(p.Values)})
		}
		c.Spec.Queries = append(c.Spec.Queries, bq)
	}
	return c, nil
}

// sized returns a slice of n of the element type p points to a slice of,
// so the generated bodies' anonymous element types need not be spelt out.
func sized[E any](_ *[]E, n int) []E { return make([]E, n) }

// versionBody is a version as Distribution sends it, with state and status
// both holding its state (decision 0023, "States").
func versionBody(v bundlev1.Version) distributiongen.ReleaseBundleV1Version {
	out := versionMetadata(v.Bundle)
	artifacts := make([]distributiongen.ReleaseBundleV1Artifact, len(v.Artifacts))
	for i, a := range v.Artifacts {
		artifacts[i] = artifactBody(a)
	}
	out.Artifacts = &artifacts
	return out
}

func versionMetadata(b model.ReleaseBundle) distributiongen.ReleaseBundleV1Version {
	out := distributiongen.ReleaseBundleV1Version{
		Name: b.Name, Version: b.Version,
		State: distributiongen.ReleaseBundleV1VersionState(b.State), Status: httpkit.PtrTo(string(b.State)),
		CreatedBy: httpkit.PtrTo(b.CreatedBy), Archived: httpkit.PtrTo(b.Archived),
	}
	if !b.Created.IsZero() {
		out.Created = httpkit.PtrTo(b.Created.UTC())
	}
	if b.DistributedBy != "" {
		out.DistributedBy = httpkit.PtrTo(b.DistributedBy)
	}
	if b.Description != "" {
		out.Description = httpkit.PtrTo(b.Description)
	}
	if b.StoringRepository != "" {
		out.StoringRepository = httpkit.PtrTo(b.StoringRepository)
	}
	if b.Notes.Content != "" {
		out.ReleaseNotes = &distributiongen.ReleaseBundleV1VersionReleaseNotes{
			Content: b.Notes.Content,
			Syntax:  httpkit.PtrTo(distributiongen.ReleaseBundleV1VersionReleaseNotesSyntax(b.Notes.Syntax)),
		}
	}
	return out
}

func artifactBody(a model.BundleArtifact) distributiongen.ReleaseBundleV1Artifact {
	out := distributiongen.ReleaseBundleV1Artifact{
		Checksum: &a.Checksums.SHA256, SourceRepoPath: &a.SourcePath, RepoPath: &a.SourcePath, TargetRepoPath: &a.TargetPath,
	}
	props := sized(out.Props, len(a.Props))
	for j, p := range a.Props {
		props[j].Key, props[j].Values = &p.Key, httpkit.PtrTo(append([]string{}, p.Values...))
	}
	out.Props = &props
	return out
}

// writeBody adds the source write fields to the existing version projection.
// The deprecated ID in the request spec is only metadata: every AQL query
// actually ran on the local Artifactory instance.
func (s DistributionAPI) writeBody(v bundlev1.Version) distributiongen.ReleaseBundleV1WriteVersion {
	meta := versionMetadata(v.Bundle)
	out := distributiongen.ReleaseBundleV1WriteVersion{
		Name: meta.Name, Version: meta.Version, State: meta.State, Status: meta.Status, Created: meta.Created,
		CreatedBy: meta.CreatedBy, Description: meta.Description, ReleaseNotes: meta.ReleaseNotes, Archived: meta.Archived,
		StoringRepository: meta.StoringRepository, DistributedBy: meta.DistributedBy, Spec: specBody(v.Bundle),
	}
	var total int64
	artifacts := sized(out.Artifacts, len(v.Artifacts))
	for i, a := range v.Artifacts {
		base := artifactBody(a)
		e := &artifacts[i]
		e.Checksum, e.Props, e.RepoPath = base.Checksum, base.Props, base.RepoPath
		e.SourceRepoPath, e.WriteSourceRepoPath = base.SourceRepoPath, base.SourceRepoPath
		e.TargetRepoPath, e.WriteTargetRepoPath = base.TargetRepoPath, base.TargetRepoPath
		if s.System != nil && s.System.InstanceID != "" {
			e.SourceArtifactoryId = &s.System.InstanceID
		}
		total += a.Size
	}
	out.Artifacts = &artifacts
	out.ArtifactsSize = &total
	// A successful immediate sign commits the store work item with the
	// version. Neither this work item nor an OPEN write queues an Xray scan.
	if v.Bundle.State == model.BundleSigned {
		out.StateDetails = httpkit.PtrTo(string(bundlev1.ViewInProgress))
	}
	out.XrayTriggeringStatus = httpkit.PtrTo(distributiongen.NOTTRIGGERED)
	return out
}

func specBody(b model.ReleaseBundle) *distributiongen.ReleaseBundleSpec {
	out := &distributiongen.ReleaseBundleSpec{}
	if b.ProjectKey != "" {
		out.ProjectKey = &b.ProjectKey
	}
	if b.SourceArtifactoryID != "" {
		out.SourceArtifactoryId = &b.SourceArtifactoryID
	}
	if b.Spec.ExcludePropsPatterns != nil {
		out.ExcludePropsPatterns = &b.Spec.ExcludePropsPatterns
	}
	out.Queries = sized(&out.Queries, len(b.Spec.Queries))
	for i, q := range b.Spec.Queries {
		item := &out.Queries[i]
		item.Aql = q.AQL
		if q.Name != "" {
			item.QueryName = &q.Name
		}
		if q.ExcludePropsPatterns != nil {
			item.ExcludePropsPatterns = &q.ExcludePropsPatterns
		}
		if q.Mappings != nil {
			mappings := sized(item.Mappings, len(q.Mappings))
			for j, m := range q.Mappings {
				mappings[j].Input, mappings[j].Output = m.Input, m.Output
			}
			item.Mappings = &mappings
		}
		if q.AddedProps != nil {
			props := sized(item.AddedProps, len(q.AddedProps))
			for j, p := range q.AddedProps {
				props[j].Key, props[j].Values = p.Key, httpkit.PtrTo(append([]string{}, p.Values...))
			}
			item.AddedProps = &props
		}
	}
	return out
}

// versionService is the version service for a create or update, which
// must be able to sign when sign asks for it: 501 otherwise.
func (s DistributionAPI) versionService(ctx context.Context, sign bool) (*bundlev1.Service, error) {
	if sign {
		return s.signer(ctx)
	}
	return s.bundles(ctx)
}

// CreateReleaseBundleV1Version creates a version, 201, or returns the one
// a dry run would create, 200: the only answers jf ds rbc accepts. With
// sign_immediately or a passphrase the version is stored signed, and the
// 201 carries the manifest's SHA-256 in X-Checksum-Sha256, which jf ds rbc
// --sign reads ([S] jfrog-client-go distribution/services/create.go:72); a
// dry run signs nothing and sends no digest.
func (s DistributionAPI) CreateReleaseBundleV1Version(
	ctx context.Context,
	req distributiongen.CreateReleaseBundleV1VersionRequestObject,
) (distributiongen.CreateReleaseBundleV1VersionResponseObject, error) {
	body := httpkit.Deref(req.Body)
	sign := signing(body.SignImmediately, req.Params.XGPGPASSPHRASE)
	svc, err := s.versionService(ctx, sign && !httpkit.Deref(body.DryRun))
	if err != nil {
		return nil, err
	}
	c, err := contentOf(body)
	if err != nil {
		return nil, err
	}
	c.Sign, c.Passphrase = sign, httpkit.Deref(req.Params.XGPGPASSPHRASE)
	v, err := svc.Create(ctx, body.Name, body.Version, httpkit.Deref(req.Params.Project), c)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	if c.DryRun {
		return distributiongen.CreateReleaseBundleV1Version200JSONResponse(s.writeBody(v)), nil
	}
	return distributiongen.CreateReleaseBundleV1Version201JSONResponse{
		Body:    s.writeBody(v),
		Headers: distributiongen.CreateReleaseBundleV1Version201ResponseHeaders{XChecksumSha256: digestOf(v, sign)},
	}, nil
}

// UpdateReleaseBundleV1Version replaces an OPEN version's content, 200; a
// signed one answers 400. With sign_immediately or a passphrase it is
// signed in the same transaction and the 200 carries X-Checksum-Sha256.
func (s DistributionAPI) UpdateReleaseBundleV1Version(
	ctx context.Context,
	req distributiongen.UpdateReleaseBundleV1VersionRequestObject,
) (distributiongen.UpdateReleaseBundleV1VersionResponseObject, error) {
	u := httpkit.Deref(req.Body)
	sign := signing(u.SignImmediately, req.Params.XGPGPASSPHRASE)
	svc, err := s.versionService(ctx, sign && !httpkit.Deref(u.DryRun))
	if err != nil {
		return nil, err
	}
	// The update body is the create body without name and version; its
	// spec has the same type, its release notes a syntax type of their own.
	body := distributiongen.ReleaseBundleCreation{
		Description: u.Description, DryRun: u.DryRun, Spec: u.Spec, StoringRepository: u.StoringRepository, SigningKeyAlias: u.SigningKeyAlias,
	}
	if u.ReleaseNotes != nil {
		body.ReleaseNotes = &struct {
			Content string                                                   `json:"content"`
			Syntax  *distributiongen.ReleaseBundleCreationReleaseNotesSyntax `json:"syntax,omitempty"`
		}{Content: u.ReleaseNotes.Content}
		if u.ReleaseNotes.Syntax != nil {
			body.ReleaseNotes.Syntax = httpkit.PtrTo(distributiongen.ReleaseBundleCreationReleaseNotesSyntax(*u.ReleaseNotes.Syntax))
		}
	}
	c, err := contentOf(body)
	if err != nil {
		return nil, err
	}
	c.Sign, c.Passphrase = sign, httpkit.Deref(req.Params.XGPGPASSPHRASE)
	v, err := svc.Update(ctx, req.ReleaseBundleName, req.ReleaseBundleVersion, c)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	return distributiongen.UpdateReleaseBundleV1Version200JSONResponse{
		Body:    s.writeBody(v),
		Headers: distributiongen.UpdateReleaseBundleV1Version200ResponseHeaders{XChecksumSha256: digestOf(v, sign && !c.DryRun)},
	}, nil
}

// GetReleaseBundleV1VersionDetails answers a version, or with format jws or
// jose a signed version's JWS (signedForm); an OPEN one has none, 404.
func (s DistributionAPI) GetReleaseBundleV1VersionDetails(
	ctx context.Context,
	req distributiongen.GetReleaseBundleV1VersionDetailsRequestObject,
) (distributiongen.GetReleaseBundleV1VersionDetailsResponseObject, error) {
	svc, err := s.bundles(ctx)
	if err != nil {
		return nil, err
	}
	format := distributiongen.GetReleaseBundleV1VersionDetailsParamsFormat("json")
	if req.Params.Format != nil {
		format = *req.Params.Format
	}
	if !format.Valid() {
		return nil, httpkit.BadRequestf("format %q is not json, jws or jose", format)
	}
	v, err := svc.Get(ctx, req.ReleaseBundleName, req.ReleaseBundleVersion)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	if format != distributiongen.Json {
		return signedForm(v, format)
	}
	return distributiongen.GetReleaseBundleV1VersionDetails200JSONResponse(versionBody(v)), nil
}

// GetReleaseBundleV1VersionSha256 answers HEAD: the signed manifest's
// SHA-256 in X-Checksum-Sha256 for a signed or stored version, 404 for an
// unknown or OPEN one, which has no signed manifest.
func (s DistributionAPI) GetReleaseBundleV1VersionSha256(
	ctx context.Context,
	req distributiongen.GetReleaseBundleV1VersionSha256RequestObject,
) (distributiongen.GetReleaseBundleV1VersionSha256ResponseObject, error) {
	svc, err := s.bundles(ctx)
	if err != nil {
		return nil, err
	}
	v, err := svc.Get(ctx, req.ReleaseBundleName, req.ReleaseBundleVersion)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	if v.Bundle.State.Editable() || v.Bundle.ManifestSHA256 == "" {
		return distributiongen.GetReleaseBundleV1VersionSha256404Response{}, nil
	}
	return distributiongen.GetReleaseBundleV1VersionSha256200Response{
		Headers: distributiongen.GetReleaseBundleV1VersionSha256200ResponseHeaders{
			XChecksumSha256: httpkit.PtrTo(v.Bundle.ManifestSHA256),
		},
	}, nil
}

// GetLatestReleaseBundleV1Version answers the name's newest version.
func (s DistributionAPI) GetLatestReleaseBundleV1Version(
	ctx context.Context,
	req distributiongen.GetLatestReleaseBundleV1VersionRequestObject,
) (distributiongen.GetLatestReleaseBundleV1VersionResponseObject, error) {
	svc, err := s.bundles(ctx)
	if err != nil {
		return nil, err
	}
	v, err := svc.Latest(ctx, req.ReleaseBundleName)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	return distributiongen.GetLatestReleaseBundleV1Version200JSONResponse(versionBody(v)), nil
}

// nextLink names the page after one of n versions from offset, keeping
// the query the client sent; nil on the last page.
func nextLink(ctx context.Context, path string, offset, n int, more bool) *string {
	if !more {
		return nil
	}
	return httpkit.PtrTo(httpkit.NextLink(path, httpkit.RawSearchQuery(ctx), "start_pos", strconv.Itoa(offset+n)))
}

// startPos is a list's start_pos, 0 when absent; a negative one is 400.
func startPos(p *int) (int, error) {
	offset := httpkit.Deref(p)
	if offset < 0 {
		return 0, httpkit.BadRequestf("start_pos %d is negative", offset)
	}
	return offset, nil
}

// GetAllBundles lists every version newest first, a page from start_pos.
func (s DistributionAPI) GetAllBundles(
	ctx context.Context,
	req distributiongen.GetAllBundlesRequestObject,
) (distributiongen.GetAllBundlesResponseObject, error) {
	svc, err := s.bundles(ctx)
	if err != nil {
		return nil, err
	}
	offset, err := startPos(req.Params.StartPos)
	if err != nil {
		return nil, err
	}
	page, more, err := svc.List(ctx, offset)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	out := distributiongen.GetAllBundles200JSONResponse{}
	out.Body = sized(&out.Body, len(page))
	for i, b := range page {
		state := string(b.State)
		out.Body[i].Name, out.Body[i].Version = httpkit.PtrTo(b.Name), httpkit.PtrTo(b.Version)
		out.Body[i].State, out.Body[i].Status = &state, &state
	}
	out.Headers.Link = nextLink(ctx, bundlesPath, offset, len(page), more)
	return out, nil
}

// GetReleaseBundleV1VersionsByName lists a name's versions newest first, a
// page from start_pos; 404 when the name has none.
func (s DistributionAPI) GetReleaseBundleV1VersionsByName(
	ctx context.Context,
	req distributiongen.GetReleaseBundleV1VersionsByNameRequestObject,
) (distributiongen.GetReleaseBundleV1VersionsByNameResponseObject, error) {
	svc, err := s.bundles(ctx)
	if err != nil {
		return nil, err
	}
	offset, err := startPos(req.Params.StartPos)
	if err != nil {
		return nil, err
	}
	page, more, err := svc.ListByName(ctx, req.ReleaseBundleName, offset)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	out := distributiongen.GetReleaseBundleV1VersionsByName200JSONResponse{}
	out.Body = sized(&out.Body, len(page))
	for i, b := range page {
		state := string(b.State)
		out.Body[i].Version, out.Body[i].State, out.Body[i].Status = httpkit.PtrTo(b.Version), &state, &state
		if !b.Created.IsZero() {
			out.Body[i].Created = httpkit.PtrTo(b.Created.UTC())
		}
	}
	path := bundlesPath + "/" + url.PathEscape(req.ReleaseBundleName)
	out.Headers.Link = nextLink(ctx, path, offset, len(page), more)
	return out, nil
}

// DeleteReleaseBundleV1Version deletes one version, 204, which jf ds rbdel
// --delete-from-dist sends when no distribution rule is given. A signed
// version's folder in its storing repository goes with it, as JFrog's
// Distribution delete removes the stored copy (decision 0023); the
// artifacts it selected stay in their repositories. archive=true keeps the
// version and its folder and marks it archived, 204 [I]; jf never sends it.
func (s DistributionAPI) DeleteReleaseBundleV1Version(
	ctx context.Context,
	req distributiongen.DeleteReleaseBundleV1VersionRequestObject,
) (distributiongen.DeleteReleaseBundleV1VersionResponseObject, error) {
	svc, err := s.bundles(ctx)
	if err != nil {
		return nil, err
	}
	err = svc.Delete(ctx, req.ReleaseBundleName, req.ReleaseBundleVersion, httpkit.Deref(req.Params.Archive))
	if err != nil {
		return nil, apiError(ctx, err)
	}
	return distributiongen.DeleteReleaseBundleV1Version204Response{}, nil
}

// DeleteAllReleaseBundleV1Versions deletes every version of a name, 204;
// 404 when it has none; archive=true archives every version instead.
func (s DistributionAPI) DeleteAllReleaseBundleV1Versions(
	ctx context.Context,
	req distributiongen.DeleteAllReleaseBundleV1VersionsRequestObject,
) (distributiongen.DeleteAllReleaseBundleV1VersionsResponseObject, error) {
	svc, err := s.bundles(ctx)
	if err != nil {
		return nil, err
	}
	if err := svc.DeleteAll(ctx, req.ReleaseBundleName, httpkit.Deref(req.Params.Archive)); err != nil {
		return nil, apiError(ctx, err)
	}
	return distributiongen.DeleteAllReleaseBundleV1Versions204Response{}, nil
}
