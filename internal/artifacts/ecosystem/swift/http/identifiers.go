package swifthttp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	swiftfmt "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/swift"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

type identifiers struct {
	Identifiers []string `json:"identifiers"`
}

// noIdentifier is the lookup's one answer for a URL no release declares and
// for a package the caller may not read, so the answer tells neither from
// the other (JFrog 7.184.0 answers 404 for both).
func noIdentifier() error {
	return bad(http.StatusNotFound, "Swift package identifier mapping not found")
}

// identifiers answers which packages a repository URL stands for, which
// SwiftPM asks for every URL dependency under --replace-scm-with-registry.
// URLs compare exactly, as captured on JFrog 7.184.0. Through a virtual
// repository the members' identifiers join in the walk's order, and a
// failing member is passed over as in the release list.
func (h handler) identifiers(w http.ResponseWriter, r *http.Request, repositoryURL string) {
	c := pkgroute.RequestFrom(r).Repo
	isVirtual := c.Class == repo.Virtual
	// A virtual repository has no permission target of its own, so its
	// members decide (decision 0008, R3 and R10). Elsewhere a caller who may
	// read nothing is answered before any lookup or upstream request.
	if !isVirtual && !h.k.CanFolder(r, "", api.ActionRead) {
		if p, ok := kernel.FromContext(r.Context()); !ok || p.Anonymous {
			h.k.Error(w, r, kernel.ErrUnauthenticated)
			return
		}
		h.k.Error(w, r, noIdentifier())
		return
	}
	if err := h.k.CheckBlackedOut(r, pkgroute.RequestFrom(r).Rest); err != nil {
		h.k.Error(w, r, err)
		return
	}
	parts, err := pkgroute.Collect(h.k, r, "", func(mr *http.Request) ([]string, error) {
		ids, err := h.memberIdentifiers(mr, repositoryURL)
		if isVirtual {
			h.k.WarnPassedOver(mr, err)
		}
		return ids, err
	})
	if err != nil {
		if unnamed(err) {
			err = noIdentifier()
		}
		h.k.Error(w, r, err)
		return
	}
	ids, _ := swiftfmt.Identifiers{}.Merge(r.Context(), parts)
	if len(ids) == 0 {
		h.k.Error(w, r, noIdentifier())
		return
	}
	writeJSON(w, r, identifiers{Identifiers: ids})
}

// unnamed reports whether err says only that there is no identifier to show
// the caller: the upstream or the cache has none, or the caller's Read went
// while the lookup ran. The download policy's refusal keeps its own text.
func unnamed(err error) bool {
	var answer *apierror.Error
	return !pkgroute.IsRefusal(err) && (errors.Is(err, kernel.ErrNotFound) ||
		errors.Is(err, source.ErrDenied) || errors.Is(err, kernel.ErrForbidden) ||
		errors.As(err, &answer) && answer.Status == http.StatusNotFound)
}

// memberIdentifiers is what the repository of mr, not a virtual one, names
// for repositoryURL to the caller.
func (h handler) memberIdentifiers(mr *http.Request, repositoryURL string) ([]string, error) {
	c := pkgroute.RequestFrom(mr).Repo
	if c.Class == repo.Remote {
		return h.remoteIdentifiers(mr, repositoryURL)
	}
	ids, err := swiftfmt.FindIdentifiers(mr.Context(), h.k.DB().Items(), c, repositoryURL,
		func(path string) bool { return h.k.Can(mr, path, api.ActionRead) })
	if err != nil {
		return nil, fmt.Errorf("swift: identifiers: %w", err)
	}
	return ids, nil
}

// parseIdentifiers reads an upstream's answer, dropping what is no valid
// identifier: it is the upstream's word, and a name goes on to become a
// folder whose Read permission is asked. They come back sorted, each once.
func parseIdentifiers(body io.Reader) ([]string, error) {
	var out struct {
		Identifiers []any `json:"identifiers"`
	}
	data, err := io.ReadAll(io.LimitReader(body, remoteMetadataLimit+1))
	if err != nil || len(data) > remoteMetadataLimit || json.Unmarshal(data, &out) != nil ||
		out.Identifiers == nil {
		return nil, remoteInvalid()
	}
	var ids []string
	for _, value := range out.Identifiers {
		id, _ := value.(string)
		if _, ok := swiftfmt.ParseIdentifier(id); ok {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// remoteIdentifiers asks the upstream of mr, or its cached answer, and keeps
// the packages whose folder the caller may read now: each is checked against
// current authority after the answer is in hand, so a cached one discloses
// nothing a Read taken away since would hide.
func (h handler) remoteIdentifiers(mr *http.Request, repositoryURL string) ([]string, error) {
	// A URL is no path, so its digest names the cached document.
	digest := sha256.Sum256([]byte(repositoryURL))
	external, err := upstreamURL(pkgroute.RequestFrom(mr).Repo, "identifiers", "url", repositoryURL)
	if err != nil {
		return nil, err
	}
	result, err := h.k.Read(mr, source.Resource{
		Kind:              source.ResourceKindMetadata,
		Path:              ".swift-identifiers/" + hex.EncodeToString(digest[:]) + ".json",
		ExternalURL:       external,
		CheckURL:          withinRegistry(external),
		NoCrossOriginAuth: true,
		Method:            http.MethodGet,
		Accept:            "application/vnd.swift.registry.v1+json, application/json",
		ExpectedContentTypes: []string{
			"application/vnd.swift.registry.v1+json",
			"application/json",
		},
		// The document describes the whole repository, so Read is asked at
		// its root, and again below at each package it names.
		PermissionFolder: true,
		Variant:          "swift-identifiers-v1",
		ValidateMetadata: validateJSON(remoteMetadataLimit, func(body io.Reader) error {
			_, err := parseIdentifiers(body)
			return err
		}),
	})
	if err != nil {
		return nil, fmt.Errorf("swift: remote identifiers: %w", err)
	}
	result, err = h.metadataStream(mr, result, remoteMetadataLimit)
	if err != nil {
		return nil, err
	}
	defer result.Stream.Body.Close()
	if result.CheckFolder == nil {
		return nil, remoteInvalid()
	}
	named, err := parseIdentifiers(result.Stream.Body)
	if err != nil {
		return nil, err
	}
	ids, err := h.readableIdentifiers(mr, named, result.CheckFolder)
	if err != nil {
		return nil, err
	}
	if len(ids) > 0 && result.Used != nil {
		_ = result.Used(mr.Context())
	}
	return ids, nil
}

// readableIdentifiers keeps the first swiftfmt.MaxIdentifiers of named whose
// package folder the caller may read and check admits. The bound comes before
// check, which reads the store, so a long upstream answer costs no more.
func (h handler) readableIdentifiers(
	mr *http.Request, named []string, check func(context.Context, string) error,
) ([]string, error) {
	var ids, folders []string
	for _, id := range named {
		p, _ := swiftfmt.ParseIdentifier(id)
		if folder := p.Scope + "/" + p.Name; h.k.CanFolder(mr, folder, api.ActionRead) {
			ids, folders = append(ids, id), append(folders, folder)
		}
		if len(ids) == swiftfmt.MaxIdentifiers {
			break
		}
	}
	var out []string
	for i, folder := range folders {
		switch err := check(mr.Context(), folder); {
		case errors.Is(err, source.ErrDenied), pkgroute.IsRefusal(err):
		case err != nil:
			return nil, fmt.Errorf("swift: identifier permission: %w", pkgroute.SourceError(err, false))
		default:
			out = append(out, ids[i])
		}
	}
	return out, nil
}
