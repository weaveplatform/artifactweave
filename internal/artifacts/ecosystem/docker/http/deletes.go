package dockerhttp

import (
	"errors"
	"net/http"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/registry"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// deleteManifest serves DELETE .../manifests/<tag or digest> (end-9): by
// tag, the tag folder goes; by digest, every folder holding the manifest
// does, its tags with it. It answers 202 with no body. A reference that
// is neither a valid tag nor a valid digest, a reserved name and a digest
// under another algorithm name no manifest the registry stores, and answer
// 404 MANIFEST_UNKNOWN as an absent one does (decision 0031). Delete is
// asked on each folder that goes (requireDelete).
func (g *Registry) deleteManifest(w http.ResponseWriter, r *http.Request, q Request) {
	if err := g.requireDelete(r, q); err != nil {
		g.writeErr(w, r, err)
		return
	}
	err := kernel.ErrNotFound
	o := g.owner(r, q)
	switch {
	case strings.Contains(q.Reference, ":"):
		if hex, ok := layout.SHA256Hex(q.Reference); ok {
			err = g.uploads.DeleteManifest(r.Context(), o, hex)
		}
	case layout.ValidTag(q.Reference) && !layout.ReservedTag(q.Reference):
		err = g.uploads.DeleteTag(r.Context(), o, q.Reference)
	}
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		Write(w, manifestUnknown(q))
	case err != nil:
		g.writeErr(w, r, err)
	default:
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusAccepted)
	}
}

// requireDelete asks Delete on every folder the delete q removes: the tag's
// own, or each that holds the digest, and refuses the whole delete when one
// does not allow it. A digest no folder holds, and a reference that can name
// none, are asked on the image, so that a caller without Delete there gets
// one refusal whether or not the digest exists.
func (g *Registry) requireDelete(r *http.Request, q Request) error {
	var folders []string
	if hex, ok := layout.SHA256Hex(q.Reference); ok {
		var err error
		folders, err = layout.ManifestFolders(r.Context(), g.store.Items(), q.Repo.Key, q.Name, hex)
		if err != nil {
			return err //nolint:wrapcheck // the layout names itself
		}
	} else if layout.ValidTag(q.Reference) && !layout.ReservedTag(q.Reference) {
		folders = []string{q.Reference}
	}
	if len(folders) == 0 {
		return q.Require(r, q.Name+"/", api.ActionDelete)
	}
	for _, f := range folders {
		for _, path := range registry.FolderPaths(q.Name, f) {
			if err := q.Require(r, path, api.ActionDelete); err != nil {
				return err
			}
		}
	}
	return nil
}
