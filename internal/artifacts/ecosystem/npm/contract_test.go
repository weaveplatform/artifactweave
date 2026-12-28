package npm_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/apptest"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/formattest"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/npm"
)

// A version is its tarball at the canonical path; "beta" is scoped, so the
// scope's folder is in both the path and the file name. Each version also
// has a copy of its tarball under another name, which strict layout stores
// but does not index, and a provenance bundle beside the canonical one, whose
// predicate type the index records. Dist-tags and deprecation are the
// properties the index follows.
func TestUnitContract(t *testing.T) {
	formattest.Run(t, formattest.Format{
		Type: repo.NPM,
		Version: func(p, v string, n int) formattest.Version {
			name := map[string]string{"alpha": "alpha", "beta": "@formattest/beta"}[p]
			version := v + ".0"
			body := tgz(file{name: "package/package.json", body: fmt.Sprintf(
				`{"name":%q,"version":%q,"description":"deploy %d"}`, name, version, n)})
			canonical := npm.CanonicalPath(name, version)
			bundle := npm.AttestationPath(name, version)
			return formattest.Version{
				Package: name, Version: version,
				Files: []formattest.File{
					{Path: canonical, Body: body},
					{Path: bundle, Body: bundleOf(name, version, body), SidecarOf: canonical},
					{Path: strings.TrimSuffix(canonical, ".tgz") + "-copy.tgz", Body: body},
				},
				Linked: []string{canonical},
			}
		},
		Properties: []model.Properties{
			{npm.PropDistTag: {"beta"}},
			{npm.PropDistTag: {"beta", "next"}, npm.PropDeprecated: {"use 2.0.0"}},
		},
	}, apptest.FormatBackends())
}
