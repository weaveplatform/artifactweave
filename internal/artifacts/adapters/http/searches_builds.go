package artifactshttp

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/build"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// The build searches (decision 0012, research 22 §2) read build-info
// through the build store and service (decision 0014): which runs depend on
// a file, and which files a run produced.

const (
	mediaDependencySearch     = "application/vnd.org.jfrog.artifactory.search.DependencyBuilds+json"
	mediaBuildArtifactsSearch = "application/vnd.org.jfrog.artifactory.search.BuildArtifactsSearchResult+json"
)

func (r searchResponse) VisitSearchBuildArtifactsResponse(w http.ResponseWriter) error {
	return r.write(w)
}

// SearchDependency answers the dependency search: the build numbers with a
// run the caller may read that lists a dependency with the SHA-1, each
// once, in the order their runs were published.
func (s ArtifactoryAPI) SearchDependency(
	ctx context.Context,
	req artgen.SearchDependencyRequestObject,
) (artgen.SearchDependencyResponseObject, error) {
	r, err := s.newSearch(ctx, false)
	if err != nil {
		return nil, err
	}
	sha1 := strings.ToLower(req.Params.Sha1)
	if !checksumHex["sha1"].MatchString(sha1) {
		return nil, httpkit.BadRequestf("%s is not a hex sha1 checksum", req.Params.Sha1)
	}
	a, limit := buildAccess{r.acc}, r.Capped(0)
	// The builds named so far, so each is named once: a key per build the
	// answer names, never per dependency row, and no more than limit when
	// the result cap sets one, since the walk ends at the last.
	seen := map[[3]string]bool{}
	pages := kernel.NewPages(
		func(ctx context.Context, p kernel.Page) ([]model.BuildRun, string, error) {
			refs, next, err := r.st.Builds().DependencyPage(ctx, kernel.Checksums{SHA1: sha1}, p)
			if err != nil {
				return nil, "", s.InternalError(ctx, "dependency search", err)
			}
			var out []model.BuildRun
			for _, ref := range refs {
				run := ref.Run
				id := [3]string{run.ProjectKey, run.Name, run.Number}
				if seen[id] {
					continue
				}
				repoKey, doc := model.Build{
					ProjectKey: run.ProjectKey,
					Name:       run.Name,
					Number:     run.Number,
					Started:    run.Started,
				}.DocumentItem()
				if !a.Build(repoKey, doc, false, api.ActionRead) {
					continue
				}
				seen[id] = true
				out = append(out, run)
				if len(seen) == limit {
					return out, "", nil
				}
			}
			return out, next, nil
		},
		kernel.MaxLimit,
	)
	l, err := httpkit.StreamList(
		ctx,
		pages,
		func(run model.BuildRun) (map[string]any, bool, error) {
			u := buildURI(ctx, run.Name, run.Number)
			if run.ProjectKey != "" {
				u += "?project=" + url.QueryEscape(run.ProjectKey)
			}
			return map[string]any{"uri": u}, true, nil
		},
		streamedResults(ctx, mediaDependencySearch),
	)
	if err != nil {
		return nil, err //nolint:wrapcheck // Internal's error, already an answer
	}
	return streamed{l}, nil
}

// SearchBuildArtifacts answers the build artifacts search: the download
// URLs of the files a run of the default project produced, the run chosen
// by number (or LATEST) or else by the status of its latest promotion, as
// build.Service.Find chooses it, and the files as a promotion finds them
// (build.Service.SearchArtifacts), in the repositories in repos, narrowed to
// the paths any mapping matches in full. It checks the body before the
// caller and answers 404 whenever it finds no file, as Artifactory's
// BuildArtifactsSearchResource does. The anonymous user may search while
// anonymous access is on, as that resource asks only isAuthenticated,
// which 7.161.26's anonymous user is; it still needs read on the run and
// sees only the files it may read.
func (s ArtifactoryAPI) SearchBuildArtifacts(
	ctx context.Context,
	req artgen.SearchBuildArtifactsRequestObject,
) (artgen.SearchBuildArtifactsResponseObject, error) {
	body := req.JSONBody
	if body == nil {
		body = req.ApplicationVndOrgJfrogArtifactorySearchBuildArtifactsRequestPlusJSONBody
	}
	if body == nil {
		body = &artgen.SearchBuildArtifactsJSONRequestBody{}
	}
	number, status := blank(httpkit.Deref(body.BuildNumber)), blank(httpkit.Deref(body.BuildStatus))
	switch {
	case blank(body.BuildName) == "":
		return nil, httpkit.BadRequestf("Cannot search without build name.")
	case number == "" && status == "":
		return nil, httpkit.BadRequestf("Cannot search without build number or build status.")
	case number != "" && status != "":
		return nil, httpkit.BadRequestf(
			"Cannot search with both build number and build status parameters, " +
				"please omit build number if your are looking for latest build by status " +
				"or omit build status to search for specific build version.",
		)
	}
	r, err := s.newSearch(ctx, false)
	if err != nil {
		return nil, err
	}
	var mappings []*regexp.Regexp
	for _, m := range httpkit.Deref(body.Mappings) {
		if httpkit.Deref(m.Input) == "" {
			continue
		}
		re, err := regexp.Compile(`^(?:` + *m.Input + `)$`)
		if err != nil {
			return nil, httpkit.BadRequestf(
				"mapping %q is not a regular expression: %v",
				*m.Input,
				err,
			)
		}
		mappings = append(mappings, re)
	}
	var in func(model.Item) bool
	if refs := r.RefsOf(ctx, httpkit.Deref(body.Repos)); refs != nil {
		in = func(it model.Item) bool { return refs[aql.RepoRef{Key: it.RepoKey, Cached: it.Cached}] }
	}
	missing := noBuildArtifacts(body.BuildName, number, status)
	which := number
	if which == "" {
		which = build.Latest
	}
	svc, a := s.builds(r.st), buildAccess{r.acc}
	b, err := svc.Find(ctx, "", body.BuildName, which, status, a)
	if err != nil {
		return nil, s.buildError(ctx, r.Principal, "", missing, err)
	}
	items, err := svc.SearchArtifacts(ctx, b, in, a)
	if err != nil {
		return nil, s.InternalError(ctx, "build artifacts search", err)
	}
	limit := r.Capped(0)
	entries := []map[string]any{}
	for _, it := range items {
		full := it.FullPath()
		if len(mappings) > 0 &&
			!slices.ContainsFunc(
				mappings,
				func(re *regexp.Regexp) bool { return re.MatchString(full) },
			) {
			continue
		}
		entries = append(entries, map[string]any{
			"downloadUri": itemkit.DownloadURI(ctx, it.ReportedRepoKey(), full),
		})
		if len(entries) == limit {
			break
		}
	}
	if len(entries) == 0 {
		return nil, apierror.New(http.StatusNotFound, missing)
	}
	return answer(ctx, mediaBuildArtifactsSearch, results(entries)), nil
}

// blank is s, or empty when s is only white space, which Artifactory's
// isBlank treats as missing.
func blank(s string) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	return s
}

// noBuildArtifacts is Artifactory's message for a build artifacts search
// that finds no file, naming the number asked for or else the status.
func noBuildArtifacts(name, number, status string) string {
	msg := fmt.Sprintf("Could not find any build artifacts for build '%s'", name)
	switch {
	case number != "":
		msg += fmt.Sprintf(" number '%s'", number)
	case status != "":
		msg += fmt.Sprintf(" status '%s'", status)
	}
	return msg
}
