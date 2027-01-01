package artifactshttp

import (
	"context"
	"errors"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
)

// manifestEdit is what differs in a property edit that names the signed
// statement of a release bundle v2 version. Whoever may annotate the bundle
// annotates that file: the release bundle section of the permissions
// decides, not the artifact section, so the artifact checks of the edit are
// not made for it and the releases module is asked instead (decision 0046).
// A caller with Annotate on the repository as an artifact and none on the
// bundle is refused.
type manifestEdit struct {
	s               ArtifactoryAPI
	bundle, version string
	// open is whether the releases module decides this edit: the path is
	// a statement's and the module is there to ask. Without the module the
	// path is like any other of the storing repository.
	open bool
}

func (s ArtifactoryAPI) manifestEditOf(v storageView) manifestEdit {
	bundle, version, ok := artifactsapi.ManifestOf(v.repo.Key, v.path)
	return manifestEdit{s: s, bundle: bundle, version: version, open: ok && s.ManifestAnnotations != nil}
}

// allows is the artifact permission of the edit, which an open edit does
// not need.
func (m manifestEdit) allows(acc itemkit.Access, v storageView) bool {
	return m.open || acc.File(v.repo, v.path, api.ActionAnnotate)
}

// admit decides an open edit before any worker is asked and before the
// file is looked up, so a caller without Read on the bundle gets one answer
// for a statement that is stored and one that is not, and a request
// without a user its 401. The format asks the module again inside the
// transaction, which is the check that holds.
//
// An edit of statistics is no property change, and Annotate on the bundle
// does not cover it: it closes the edit, is checked as on any other path,
// and then meets the storing repository's refusal.
func (m *manifestEdit) admit(ctx context.Context, v storageView, p kernel.Principal, edit propertyEdit) error {
	if !m.open {
		return nil
	}
	if edit.stats != nil || edit.shouldSkipProperties {
		m.open = false
		if !v.acc.File(v.repo, v.path, api.ActionAnnotate) {
			return httpkit.Denied(p)
		}
		return nil
	}
	err := m.s.ManifestAnnotations.AllowAnnotation(ctx, v.repo.Key, m.bundle, m.version)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, kernel.ErrForbidden):
		return httpkit.Denied(p)
	}
	return m.s.ItemError(ctx, "edit properties", err)
}

// port is the module's decision for the item service of an open edit, and
// nil, which keeps the storing repository's refusal, for every other.
func (m manifestEdit) port() artifactsapi.ManifestAnnotations {
	if !m.open {
		return nil
	}
	return m.s.ManifestAnnotations
}
