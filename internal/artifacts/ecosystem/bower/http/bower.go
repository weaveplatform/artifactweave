package bowerhttp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	bowerfmt "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/bower"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// Options configures the Bower protocol. RemoteSources serves remote
// repositories and fetches through them; nil leaves the remote class
// without a source, so a remote repository answers 501.
type Options struct{ RemoteSources *source.Service }

// Protocol returns the Bower registry protocol for the router kit, under
// /artifactory/api/bower/{repoKey}: GET and HEAD of the package list,
// search and lookup, refs and binaries, and POST /packages to register a
// package. Local and federated repositories are served from their own
// items, virtual ones from their members, and remote ones through
// o.RemoteSources when it is set; a class without a source answers 501.
// It reserves {repoKey}/reindex for the JFrog reindex operation beside the
// protocol. The virtual class's source supports no single-item lookup,
// because the protocol reads a virtual repository's members itself.
func Protocol(o Options) pkgroute.Protocol {
	sources := map[repo.Class]pkgroute.Source{
		repo.Local: pkgroute.Local{}, repo.Federated: pkgroute.Local{},
		repo.Virtual: virtualSource{},
	}
	if o.RemoteSources != nil {
		sources[repo.Remote] = pkgroute.Remote{Service: o.RemoteSources}
	}
	return pkgroute.Protocol{
		Name: "bower", Types: []repo.PackageType{repo.Bower},
		ErrorProfile: apierror.ProfileArtifactory, Sources: sources,
		Reserved: []string{"{repoKey}/reindex"},
		Routes: func(r chi.Router, k *pkgroute.Kit) {
			h := handler{k: k, sources: o.RemoteSources}
			r.Post("/packages", h.register)
			r.Get("/packages", h.packages)
			r.Head("/packages", h.packages)
			r.Get("/packages/search/{name}", h.search)
			r.Head("/packages/search/{name}", h.search)
			r.Get("/packages/{name}", h.packageByName)
			r.Head("/packages/{name}", h.packageByName)
			r.Get("/refs/{owner}/{name}", h.refs)
			r.Head("/refs/{owner}/{name}", h.refs)
			r.Get("/binaries/{owner}/{git}/{tag}", h.binary)
			r.Head("/binaries/{owner}/{git}/{tag}", h.binary)
		},
	}
}

type handler struct {
	k       *pkgroute.Kit
	sources *source.Service
}

type packageEntry struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

func (h handler) entry(r *http.Request, name string) packageEntry {
	return packageEntry{Name: name, URL: "art://" + pkgroute.RequestFrom(r).Repo.Key + "/" + name}
}

func (h handler) packageByName(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	if !bowerfmt.ValidName(name) || r.URL.RawQuery != "" {
		h.k.Error(w, r, apierror.New(http.StatusBadRequest, "invalid Bower package"))
		return
	}
	if !h.requireRead(w, r, name) || !h.resolution(w, r) {
		return
	}
	versions, err := h.versions(r, name)
	if err != nil {
		h.k.Error(w, r, pkgroute.FillMissed(pkgroute.SourceError(err, false)))
		return
	}
	if len(versions) == 0 {
		h.k.Error(w, r, apierror.New(http.StatusNotFound, "Bower package not found"))
		return
	}
	jsonAnswer(w, r, h.entry(r, name))
}

// requireRead refuses a caller who may not read folder in the request's
// repository, before anything is looked up (DV-057). A virtual repository
// has no permission target of its own: each member decides Read on what
// it serves, and a member the caller may not read is not found, so a
// caller who may read only the members is served and one who may read none
// gets the protocol's not-found (decision 0008, R3 and R10).
func (h handler) requireRead(w http.ResponseWriter, r *http.Request, folder string) bool {
	return pkgroute.RequestFrom(r).Repo.Class == repo.Virtual ||
		h.k.RequireFolder(w, r, folder, api.ActionRead)
}

// resolution refuses the package lookup and refs a client resolves a
// package from, before they are built, when the repository is blacked out:
// 7.x ignores a blacked-out repository when it resolves (R2a). It names the
// request's own path, since 7.x documents none it keeps this metadata at,
// and so the patterns do not refuse it (#216). The package list and search
// keep their answers under the blackout, as a native search does (R2b), and
// a virtual repository has no blackout.
func (h handler) resolution(w http.ResponseWriter, r *http.Request) bool {
	if err := h.k.CheckBlackedOut(r, requestPath(r)); err != nil {
		h.k.Error(w, r, err)
		return false
	}
	return true
}

// requestPath is the request's path after the repository key, which a
// blackout of metadata 7.x keeps at no documented path names. The kit has
// parsed it before any route runs.
func requestPath(r *http.Request) string {
	p, _ := pkgroute.ParsePath(pkgroute.RequestFrom(r).Rest)
	return p.String()
}

func (h handler) search(w http.ResponseWriter, r *http.Request) {
	query := chi.URLParam(r, "name")
	if !bowerfmt.ValidName(query) || r.URL.RawQuery != "" {
		h.k.Error(w, r, apierror.New(http.StatusBadRequest, "invalid Bower search"))
		return
	}
	h.list(w, r, query)
}

func (h handler) packages(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		h.k.Error(w, r, apierror.New(http.StatusBadRequest, "invalid Bower package listing"))
		return
	}
	h.list(w, r, "")
}

// list answers the package list and search, documents of the whole
// repository, after its root gate (pkgroute.Kit.RequireRoot): Read on a
// hosted or remote repository's root, and for a virtual repository Read on
// the root of any member, so a caller who may read no member is refused as
// gems' indexes and the LuaRocks manifest are (decision 0008, R3).
func (h handler) list(w http.ResponseWriter, r *http.Request, query string) {
	if !h.k.RequireRoot(w, r) {
		return
	}
	var names []string
	var err error
	if pkgroute.RequestFrom(r).Repo.Class == repo.Virtual {
		names, err = h.virtualListed(r, query)
	} else {
		catalog := pkgroute.RequestFrom(r).Repo.Class == repo.Remote && gitRemote(r)
		names, err = h.listed(r, query, catalog)
	}
	if err != nil {
		h.k.Error(w, r, pkgroute.SourceError(err, false))
		return
	}
	answer := make([]packageEntry, 0, len(names))
	for _, name := range names {
		answer = append(answer, h.entry(r, name))
	}
	jsonAnswer(w, r, answer)
}

// listed is the names of the repository of r that its package list and
// search answer: each that contains query and has a version the caller may
// read. catalog lists a Git remote's registered names alone.
func (h handler) listed(r *http.Request, query string, catalog bool) ([]string, error) {
	names, err := h.packageNames(r, query)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, name := range names {
		if query != "" && !strings.Contains(name, query) {
			continue
		}
		if catalog {
			// Bower registry search lists registered names, including Git repos
			// without semver tags. Do not issue one smart-Git request per result.
			out = append(out, name)
			continue
		}
		vs, err := h.versions(r, name)
		if pkgroute.IsFillRefusal(err) {
			// One package whose tags this caller may not cache must not fail the
			// whole list, so it is left out as one without a version [I].
			continue
		}
		if err != nil {
			return nil, err
		}
		if len(vs) > 0 {
			out = append(out, name)
		}
	}
	return out, nil
}

func (h handler) refs(w http.ResponseWriter, r *http.Request) {
	if dependencyRewrite(pkgroute.RequestFrom(r).Repo) {
		var err error
		r, err = h.dependencyRequest(r)
		if err != nil {
			h.k.Error(w, r, pkgroute.SourceError(err, false))
			return
		}
	}
	if chi.URLParam(r, "owner") != pkgroute.RequestFrom(r).Repo.Key &&
		dependencyRewrite(pkgroute.RequestFrom(r).Repo) {
		h.shorthandRefs(w, r)
		return
	}
	name, _, ok := identity(r, false)
	if !ok || r.URL.RawQuery != "" {
		h.k.Error(w, r, apierror.New(http.StatusBadRequest, "invalid Bower refs path"))
		return
	}
	if !h.requireRead(w, r, name) || !h.resolution(w, r) {
		return
	}
	versions, err := h.versions(r, name)
	if err != nil {
		h.k.Error(w, r, pkgroute.FillMissed(pkgroute.SourceError(err, false)))
		return
	}
	if len(versions) == 0 {
		h.k.Error(w, r, apierror.New(http.StatusNotFound, "Bower package not found"))
		return
	}
	var out strings.Builder
	for _, v := range versions {
		// bower-art-resolver 2.0.10 parses exactly 44 lowercase hex digits.
		// It uses the tag, not this opaque ref, for the binary URL.
		digest := sha256.Sum256([]byte(name + "\x00" + v))
		fmt.Fprintf(&out, "%x refs/tags/v%s\n", digest[:22], v)
	}
	textAnswer(w, r, out.String())
}

func (h handler) binary(w http.ResponseWriter, r *http.Request) {
	if dependencyRewrite(pkgroute.RequestFrom(r).Repo) {
		var err error
		r, err = h.dependencyRequest(r)
		if err != nil {
			h.k.Error(w, r, pkgroute.SourceError(err, false))
			return
		}
	}
	if h.externalBinary(w, r) {
		return
	}
	if chi.URLParam(r, "owner") != pkgroute.RequestFrom(r).Repo.Key &&
		dependencyRewrite(pkgroute.RequestFrom(r).Repo) {
		h.shorthandBinary(w, r)
		return
	}
	name, tag, ok := identity(r, true)
	if !ok || r.URL.RawQuery != "" {
		h.k.Error(w, r, apierror.New(http.StatusBadRequest, "invalid Bower binary path"))
		return
	}
	version := strings.TrimPrefix(tag, "v")
	if !bowerfmt.ValidVersion(version) {
		h.k.Error(w, r, apierror.New(http.StatusBadRequest, "invalid Bower version"))
		return
	}
	virtual := pkgroute.RequestFrom(r).Repo.Class == repo.Virtual
	if !virtual && !h.k.Require(w, r, bowerfmt.ManifestPath(name, version), api.ActionRead) {
		return
	}
	if !h.archivePolicy(w, r, name, version) {
		return
	}
	if virtual {
		h.virtualBinary(w, r, name, version, tag)
		return
	}
	versions, err := h.versions(r, name)
	if pkgroute.IsFillRefusal(err) {
		// The manifest's Read, checked above, can be granted without the
		// archive's, and only a caller who may read the archive is told which
		// right its download needs.
		archive := remoteArchivePath(name, version)
		if h.k.Require(w, r, archive, api.ActionRead) {
			h.k.Error(w, r, pkgroute.FillRefusedAt(err, archive))
		}
		return
	}
	if err != nil {
		h.k.Error(w, r, pkgroute.SourceError(err, false))
		return
	}
	if !slices.Contains(versions, version) {
		h.k.Error(w, r, apierror.New(http.StatusNotFound, "Bower version not found"))
		return
	}
	h.serveBinary(w, r, name, version, tag)
}

// archivePolicy applies the download policy to the archive a binary request
// serves before its version is looked up, so a refused archive answers the
// policy's 404 and message whether the version exists or not, rather than
// "Bower version not found" (decision 0032, RTDEV-47144). A hosted
// repository's archive is checked at the version's manifest, as localBinary
// checks it first, and a virtual repository's own patterns at the same
// path. A remote repository's blackout is checked at the path its cache
// keeps the archive at, before its upstream is asked for the refs; its
// patterns are checked there when the source boundary reads the archive.
func (h handler) archivePolicy(w http.ResponseWriter, r *http.Request, name, version string) bool {
	var err error
	if pkgroute.RequestFrom(r).Repo.Class == repo.Remote {
		err = h.k.CheckBlackedOut(r, remoteArchivePath(name, version))
	} else {
		err = h.k.CheckDownload(r, bowerfmt.ManifestPath(name, version))
	}
	if err != nil {
		h.k.Error(w, r, err)
		return false
	}
	return true
}

func identity(r *http.Request, binary bool) (name, tag string, ok bool) {
	owner := chi.URLParam(r, "owner")
	name = chi.URLParam(r, "name")
	if binary {
		name = strings.TrimSuffix(chi.URLParam(r, "git"), ".git")
	}
	if !bowerfmt.ValidName(owner) || owner != pkgroute.RequestFrom(r).Repo.Key ||
		!bowerfmt.ValidName(name) {
		return "", "", false
	}
	if binary {
		git := chi.URLParam(r, "git")
		tag = chi.URLParam(r, "tag")
		if git != name+".git" || tag == "" || strings.ContainsAny(tag, `/\`) {
			return "", "", false
		}
	}
	return name, tag, true
}

// packageNames lists the names a local, federated or remote repository
// holds; a virtual repository's are its members' (virtualListed).
func (h handler) packageNames(r *http.Request, query string) ([]string, error) {
	if pkgroute.RequestFrom(r).Repo.Class == repo.Remote {
		return h.remotePackageNames(r, query)
	}
	var out []string
	for page := (kernel.Page{Limit: kernel.MaxLimit}); ; {
		ps, next, err := h.k.DB().
			Packages().
			List(r.Context(), pkgroute.RequestFrom(r).Repo.Key, page)
		if err != nil {
			return nil, fmt.Errorf("bower list packages: %w", err)
		}
		for _, p := range ps {
			out = append(out, p.Name)
		}
		if next == "" {
			return out, nil
		}
		page.After = next
	}
}

// versions lists the versions of name whose manifest the caller may read.
// A version whose files the patterns reject stays listed, as Artifactory's
// listings keep it and refuse only the file (R3). A virtual repository's
// are its members' (virtualVersions), which leave a blacked-out member out
// as 7.x's walk does (decision 0008, R3; decision 0032, R5); a repository
// of its own keeps a blacked-out repository's package list and search, as
// a native search keeps its answer (R2b).
func (h handler) versions(r *http.Request, name string) ([]string, error) {
	class := pkgroute.RequestFrom(r).Repo.Class
	if class == repo.Virtual {
		return h.virtualVersions(r, name)
	}
	if !h.k.CanFolder(r, name, api.ActionRead) {
		return nil, nil
	}
	switch class {
	case repo.Remote:
		return h.remoteVersions(r, name)
	default:
		p, err := h.k.DB().Packages().Find(r.Context(), pkgroute.RequestFrom(r).Repo.Key, name)
		if errors.Is(err, kernel.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("bower find package: %w", err)
		}
		vs, err := h.k.DB().Packages().Versions(r.Context(), p.ID)
		if err != nil {
			return nil, fmt.Errorf("bower list versions: %w", err)
		}
		out := make([]string, 0, len(vs))
		for _, v := range vs {
			if h.k.Can(r, bowerfmt.ManifestPath(name, v.Version), api.ActionRead) {
				out = append(out, v.Version)
			}
		}
		return out, nil
	}
}

func jsonAnswer(w http.ResponseWriter, r *http.Request, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	if r.Method != http.MethodHead {
		_ = json.NewEncoder(w).Encode(value)
	}
}

func textAnswer(w http.ResponseWriter, r *http.Request, value string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(value))
	}
}

// Virtual is resolved by this package because the package index and binary
// representation are computed from ordered members, not one stored item.
type virtualSource struct{}

func (virtualSource) Item(
	context.Context,
	pkgroute.Store,
	repo.Config,
	string,
) (pkgroute.Found, error) {
	return pkgroute.Found{}, source.ErrUnsupported
}
