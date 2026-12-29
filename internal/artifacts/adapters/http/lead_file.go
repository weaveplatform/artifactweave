package artifactshttp

import (
	"context"
	"errors"
	"net/http"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// errLeadNotFound is every miss, whatever its cause, so that a caller cannot
// tell a package they may not read from one that does not exist.
var errLeadNotFound = apierror.New(http.StatusNotFound, "Not Found")

// FindPackageLeadFile answers the file that stands for a package version, as
// `jf evd create` asks for it. The eight types without a lead file answer
// 501 before the repository is looked up: 7.x was captured to answer so for
// types it lets no local repository have (research 46, "Package lead
// files").
func (s ArtifactoryAPI) FindPackageLeadFile(
	ctx context.Context,
	req artgen.FindPackageLeadFileRequestObject,
) (artgen.FindPackageLeadFileResponseObject, error) {
	st, err := s.content()
	if err != nil || s.cfg.LeadFiles == nil {
		return nil, apierror.ErrNotImplemented
	}
	_, acc, err := s.ItemCaller(ctx, st)
	if err != nil {
		return nil, err //nolint:wrapcheck // the kit's answer
	}
	body := req.Body
	if body == nil {
		body = &artgen.FindPackageLeadFileJSONRequestBody{}
	}
	for _, field := range []struct{ name, value string }{
		{"package_type", body.PackageType},
		{"package_repo_name", body.PackageRepoName},
		{"package_name", body.PackageName},
		{"package_version", body.PackageVersion},
	} {
		if field.value == "" {
			return nil, httpkit.BadRequestf("%s is required", field.name)
		}
	}
	asked := repo.PackageType(strings.ToLower(body.PackageType))
	if ecosystem.LeadKindOf(asked) == format.LeadUnsupported {
		return nil, apierror.New(http.StatusNotImplemented, "Not Implemented")
	}
	lead, err := s.cfg.LeadFiles.LeadFile(
		accessapi.WithDecider(ctx, acc.Decider), body.PackageRepoName, body.PackageName, body.PackageVersion,
	)
	switch {
	// The type asked for has a lead file, so a repository whose type has
	// none is of another type.
	case errors.Is(err, kernel.ErrNotFound), errors.Is(err, artifactsapi.ErrNoLeadFile):
		return nil, errLeadNotFound
	case err != nil:
		return nil, s.InternalError(ctx, "package lead file", err) //nolint:wrapcheck // the kit's answer
	}
	// lead has the member's type; the type asked for must be that of the
	// repository asked.
	key, _ := repo.ResolveKey(body.PackageRepoName)
	c, err := st.Repos().Get(ctx, key)
	switch {
	case errors.Is(err, kernel.ErrNotFound), err == nil && c.PackageType != asked:
		return nil, errLeadNotFound
	case err != nil:
		return nil, s.InternalError(ctx, "package lead file repository", err) //nolint:wrapcheck // the kit's answer
	}
	return artgen.FindPackageLeadFile200TextResponse(lead.Repository + ":" + lead.Path), nil
}
