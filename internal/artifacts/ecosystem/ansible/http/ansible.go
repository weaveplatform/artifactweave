package ansiblehttp

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/virtual"
	ansiblefmt "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/ansible"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/baseurl"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/middleware"
)

const maxPageBytes = 2 << 20

// Protocol returns the Galaxy v3 protocol for ansible repositories: the API
// root's version list, the collection, version list, version and import
// task reads and the archive downloads (GET and HEAD), and the collection
// publish (POST api/v3/artifacts/collections/), with the Artifactory error
// profile. Local and federated repositories read their own items; a
// virtual repository takes the local source too, because the handlers pick
// its concrete members before any source read. remote is the remote source
// service; nil leaves the remote class without a source, so a remote
// repository answers 501.
func Protocol(remote *source.Service) pkgroute.Protocol {
	sources := map[repo.Class]pkgroute.Source{
		repo.Local: pkgroute.Local{}, repo.Federated: pkgroute.Local{},
		// Virtual metadata selects concrete members before any source read.
		repo.Virtual: pkgroute.Local{},
	}
	if remote != nil {
		sources[repo.Remote] = pkgroute.Remote{Service: remote}
	}
	return pkgroute.Protocol{
		Name: "ansible", Types: []repo.PackageType{repo.Ansible},
		ErrorProfile: apierror.ProfileArtifactory, Sources: sources,
		Routes: func(r chi.Router, k *pkgroute.Kit) {
			h := handler{k: k}
			r.Get("/", h.read)
			r.Get("/*", h.read)
			r.Head("/", h.read)
			r.Head("/*", h.read)
			r.Post("/api/v3/artifacts/collections", h.publish)
			r.Post("/api/v3/artifacts/collections/", h.publish)
		},
	}
}

type handler struct{ k *pkgroute.Kit }

func writeJSON(w http.ResponseWriter, r *http.Request, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_ = json.NewEncoder(w).Encode(v)
	}
}

func (h handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	p, _ := kernel.FromContext(r.Context())
	h.k.Error(w, r, pkgroute.SourceError(err, p.Anonymous || p.Name == ""))
}

func (h handler) read(w http.ResponseWriter, r *http.Request) {
	p, err := pkgroute.ParsePath(pkgroute.RequestFrom(r).Rest)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	s := p.Segments
	if len(s) == 0 {
		writeJSON(
			w,
			r,
			http.StatusOK,
			map[string]any{"available_versions": map[string]string{"v3": "api/v3/"}},
		)
		return
	}
	if len(s) < 2 || s[0] != "api" || s[1] != "v3" {
		h.fail(w, r, missing())
		return
	}
	s = s[2:]
	switch {
	case len(s) == 3 && s[0] == "collections":
		h.collection(w, r, s[1], s[2])
	case len(s) == 4 && s[0] == "collections" && s[3] == "versions":
		h.versions(w, r, s[1], s[2])
	case len(s) == 5 && s[0] == "collections" && s[3] == "versions":
		h.version(w, r, s[1], s[2], s[4])
	case len(s) == 3 && s[0] == "imports" && s[1] == "collections":
		h.importTask(w, r, s[2])
	case len(s) == 7 && slices.Equal(s[:6], []string{"plugin", "ansible", "content", "published", "collections", "artifacts"}):
		h.artifact(w, r, s[6])
	default:
		h.fail(w, r, missing())
	}
}

func missing() error { return apierror.New(http.StatusNotFound, "Could not find resource") }

func validIdentity(ns, name string) bool {
	return ansiblefmt.ValidName(ns) && ansiblefmt.ValidName(name)
}

func (h handler) checkIdentity(w http.ResponseWriter, r *http.Request, ns, name string) bool {
	if !validIdentity(ns, name) {
		h.fail(w, r, apierror.New(http.StatusBadRequest, "invalid collection identity"))
		return false
	}
	return h.requireRead(w, r, "collections/"+ns+"/"+name, true)
}

// requireRead refuses a caller who may not read path, a folder when folder
// is set, in the request's repository before anything is looked up. A
// virtual repository is not asked: no permission target can name one
// (decision 0006), so each member decides Read on what it serves and a
// member the caller may not read is not found. A caller who may read only
// the members is served, and one who may read none gets the protocol's
// not-found (decision 0008, R3).
func (h handler) requireRead(w http.ResponseWriter, r *http.Request, path string, folder bool) bool {
	switch {
	case pkgroute.RequestFrom(r).Repo.Class == repo.Virtual:
		return true
	case folder:
		return h.k.RequireFolder(w, r, path, api.ActionRead)
	default:
		return h.k.Require(w, r, path, api.ActionRead)
	}
}

// resolution refuses the Galaxy metadata a client resolves a collection
// from, before it is built, when the repository is blacked out: 7.x ignores
// a blacked-out repository when it resolves (R2a). It names the request's
// own path, since 7.x documents none it keeps this metadata at, and so the
// patterns do not refuse it (#216).
func (h handler) resolution(w http.ResponseWriter, r *http.Request) bool {
	p, err := pkgroute.ParsePath(pkgroute.RequestFrom(r).Rest)
	if err == nil {
		err = h.k.CheckBlackedOut(r, p.String())
	}
	if err != nil {
		h.fail(w, r, err)
		return false
	}
	return true
}

type release struct {
	Meta   ansiblefmt.Metadata
	At     time.Time
	Req    *http.Request
	finish func(context.Context) error
}

type catalog struct {
	items  []release
	checks []func(context.Context) error
}

func (c catalog) finish(ctx context.Context) error {
	for _, check := range c.checks {
		if err := check(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (h handler) localVersions(r *http.Request, ns, name string) ([]release, error) {
	key := pkgroute.RequestFrom(r).Repo.Key
	p, err := h.k.DB().Packages().Find(r.Context(), key, ns+"."+name)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("ansible: package: %w", err)
	}
	versions, err := h.k.DB().Packages().Versions(r.Context(), p.ID)
	if err != nil {
		return nil, fmt.Errorf("ansible: versions: %w", err)
	}
	out := make([]release, 0, len(versions))
	for _, v := range versions {
		if !h.k.Can(r, ansiblefmt.Path(ns, name, v.Version), api.ActionRead) {
			continue
		}
		rel, ok, err := h.localRelease(r, ns, name, v)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, rel)
		}
	}
	return out, nil
}

// localRelease returns the release that the package index's version v of
// collection ns.name records, once the entry and the stored collection
// agree; ok is false when the collection is no longer stored, which leaves
// the version out.
func (h handler) localRelease(
	r *http.Request,
	ns, name string,
	v model.PackageVersion,
) (release, bool, error) {
	var m ansiblefmt.Metadata
	if err := json.Unmarshal(v.Metadata, &m); err != nil ||
		m.Namespace != ns || m.Name != name || m.Version != v.Version {
		return release{}, false, fmt.Errorf(
			"ansible: corrupt package metadata: %w", ansiblefmt.ErrArchive)
	}
	it, err := h.k.StoredItem(r, ansiblefmt.Path(ns, name, v.Version))
	if errors.Is(err, kernel.ErrNotFound) {
		return release{}, false, nil
	}
	if err != nil {
		return release{}, false, fmt.Errorf("ansible: collection item: %w", err)
	}
	if it.Item.Folder || it.Item.Actual.SHA256 != m.SHA256 {
		return release{}, false, fmt.Errorf(
			"ansible: corrupt indexed collection: %w", ansiblefmt.ErrArchive)
	}
	return release{Meta: m, At: v.Created, Req: r}, true, nil
}

// versionList is a collection's version list: how many versions it holds,
// a reader of the versions between two of its positions, and the check
// made before it is answered.
type versionList struct {
	count  int
	page   func(ctx context.Context, start, end int) ([]string, error)
	finish func(context.Context) error
}

// versionList returns the version list releases gives the request's
// repository. A local or federated repository's reads only the page it
// answers (localVersionList); a remote or virtual repository's still
// collects every release, as it must to merge its upstream's pages or its
// members' lists, within the upstream traversal's bounds.
func (h handler) versionList(r *http.Request, ns, name string) (versionList, error) {
	switch pkgroute.RequestFrom(r).Repo.Class {
	case repo.Local, repo.Federated:
		return h.localVersionList(r, ns, name)
	}
	catalog, err := h.releases(r, ns, name, "")
	if err != nil {
		return versionList{}, err
	}
	return versionList{
		count: len(catalog.items),
		page: func(_ context.Context, start, end int) ([]string, error) {
			out := make([]string, 0, end-start)
			for _, rel := range catalog.items[start:end] {
				out = append(out, rel.Meta.Version)
			}
			return out, nil
		},
		finish: catalog.finish,
	}, nil
}

// localVersionList is the version list releases gives a local or federated
// repository, read a page at a time (#1404). Read permission and the
// list's order need only each version's name: a caller who may read every
// path of the collection's folder sees every version, which the store
// counts and pages from the highest OrderKey down, the list's order
// (model.CompareGalaxy, #1426); anyone else has every name read, checked
// and ordered. Only the page's versions are then read and checked against
// their stored collections (pageStored). A version deleted, or whose
// collection went, between the count and the page leaves the page short.
func (h handler) localVersionList(r *http.Request, ns, name string) (versionList, error) {
	// An empty list until the collection's versions are counted.
	list := versionList{
		page:   func(context.Context, int, int) ([]string, error) { return nil, nil },
		finish: func(context.Context) error { return nil },
	}
	// releases' read check on the collection's folder is checkIdentity's,
	// which every version list has passed.
	key := pkgroute.RequestFrom(r).Repo.Key
	st := h.k.DB().Packages()
	p, err := st.Find(r.Context(), key, ns+"."+name)
	if errors.Is(err, kernel.ErrNotFound) {
		return list, nil
	}
	if err != nil {
		return versionList{}, fmt.Errorf("ansible: package: %w", err)
	}
	if h.k.CanAll(r, "collections/"+ns+"/"+name, api.ActionRead) {
		if list.count, err = st.CountVersions(r.Context(), p.ID); err != nil {
			return versionList{}, fmt.Errorf("ansible: versions: %w", err)
		}
		list.page = func(ctx context.Context, start, end int) ([]string, error) {
			page, err := st.VersionNamesAt(ctx, p.ID, true, start, end-start)
			if err != nil {
				return nil, fmt.Errorf("ansible: versions: %w", err)
			}
			return h.pageStored(ctx, r, ns, name, p.ID, page)
		}
		return list, nil
	}
	indexed, err := st.VersionNames(r.Context(), p.ID)
	if err != nil {
		return versionList{}, fmt.Errorf("ansible: versions: %w", err)
	}
	indexed = slices.DeleteFunc(indexed, func(v string) bool {
		return !h.k.Can(r, ansiblefmt.Path(ns, name, v), api.ActionRead)
	})
	listed := slices.SortedFunc(slices.Values(indexed), newestFirst)
	list.count = len(listed)
	list.page = func(ctx context.Context, start, end int) ([]string, error) {
		return h.pageStored(ctx, r, ns, name, p.ID, listed[start:end])
	}
	return list, nil
}

// pageStored returns the versions of page, a page of collection ns.name's
// version list, whose collections are stored, in page's order, reading
// them under ctx, the page read's own. It reads and checks them against
// their collections (localRelease) from the page's oldest end, the index's
// order, in which localVersions checks them.
func (h handler) pageStored(
	ctx context.Context,
	r *http.Request,
	ns, name string,
	packageID int64,
	page []string,
) ([]string, error) {
	stored := make(map[string]bool, len(page))
	for _, version := range slices.Backward(page) {
		v, err := h.k.DB().Packages().Version(ctx, packageID, version)
		if errors.Is(err, kernel.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("ansible: versions: %w", err)
		}
		if _, stored[version], err = h.localRelease(r.WithContext(ctx), ns, name, v); err != nil {
			return nil, err
		}
	}
	out := make([]string, 0, len(page))
	for _, v := range page {
		if stored[v] {
			out = append(out, v)
		}
	}
	return out, nil
}

// newestFirst orders collection versions from the highest semantic version
// down, the order every version list answers in, which is the reverse of
// the package index's (model.CompareGalaxy).
func newestFirst(a, b string) int { return model.CompareGalaxy(b, a) }

// releases lists the collection's releases: a local, federated or remote
// repository's own (memberReleases), or a virtual repository's merged from
// its members (virtualReleases). download, when set, is the artifact a
// download serves.
func (h handler) releases(r *http.Request, ns, name, download string) (catalog, error) {
	if pkgroute.RequestFrom(r).Repo.Class == repo.Virtual {
		return h.virtualReleases(r, ns, name, download)
	}
	out, err := h.memberReleases(r, ns, name, download)
	if err != nil {
		return catalog{}, err
	}
	out.items, _ = ansiblefmt.Releases[release]{Version: releaseVersion}.Merge(r.Context(),
		[]virtual.Part[[]release]{{Doc: out.items}})
	return out, nil
}

func releaseVersion(rel release) string { return rel.Meta.Version }

// memberReleases lists the releases of the collection that the repository
// of r, a local, federated or remote one, holds and the caller may read
// there: none when the caller may read nothing of the collection's folder.
// A hosted list comes in the index's order reversed, which is its own
// (newestFirst), so the merge's stable sort leaves versions that differ
// only in build metadata as that list orders them.
func (h handler) memberReleases(r *http.Request, ns, name, download string) (catalog, error) {
	if !h.k.CanFolder(r, "collections/"+ns+"/"+name, api.ActionRead) {
		return catalog{}, nil
	}
	if pkgroute.RequestFrom(r).Repo.Class == repo.Remote {
		return h.remoteVersions(r, ns, name, download)
	}
	releases, err := h.localVersions(r, ns, name)
	slices.Reverse(releases)
	return catalog{items: releases}, err
}

// virtualReleases merges the releases of the collection that the members
// of a virtual repository list (ansiblefmt.Releases), in the package
// handlers' walk (pkgroute.Collect): nested virtual repositories flattened
// with a cycle or a duplicate skipped (decision 0008, R2), and a member that
// is blacked out, whose patterns reject download, that the caller may read
// nothing in, or whose read misses or is refused passed over (R3, R5). A
// member's fault, an upstream's 5xx, one it cannot reach or an answer that
// fails its checks, is passed over too, with a warning in the log
// (pkgroute.Kit.WarnPassedOver) [I]. A version is the first member's that
// lists it, and its Read is that member's: no permission target can name
// the virtual repository (decision 0006), so a caller who may read only the
// members is served (R3). With no download path only a member's blackout
// refuses it, since a listing keeps a release whose archive the patterns
// reject (R3).
//
// Ansible keeps no merged metadata for virtualRetrievalCachePeriodSecs:
// 7.161.26's REST model takes the period for Chef, Conda, CRAN, Conan,
// Debian, Helm, npm and YUM alone (VirtualRepositoryConfigurationImpl
// 91-93), and its UI saves none for Ansible
// (RepoConfigDescriptorBuilder.populateVirtualTypeSpecific 849-887), though
// its Ansible model has the field (AnsibleTypeSpecificConfigModel 20), as
// pub's has (decision 0008, R8) [I].
func (h handler) virtualReleases(r *http.Request, ns, name, download string) (catalog, error) {
	var checks []func(context.Context) error
	parts, err := pkgroute.Collect(h.k, r, download, func(mr *http.Request) ([]release, error) {
		found, err := h.memberReleases(mr, ns, name, download)
		err = pkgroute.SourceError(err, false)
		h.k.WarnPassedOver(mr, err)
		if err != nil {
			return nil, err //nolint:wrapcheck // the member's answer, as the protocol gives it
		}
		checks = append(checks, found.checks...)
		return found.items, nil
	})
	if err != nil {
		return catalog{}, err //nolint:wrapcheck // the kit's answer or a member's fault, as it is
	}
	items, _ := ansiblefmt.Releases[release]{Version: releaseVersion}.Merge(r.Context(), parts)
	return catalog{items: items, checks: checks}, nil
}

func (h handler) collection(w http.ResponseWriter, r *http.Request, ns, name string) {
	if !h.checkIdentity(w, r, ns, name) || !h.resolution(w, r) {
		return
	}
	catalog, err := h.releases(r, ns, name, "")
	rels := catalog.items
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if err := catalog.finish(r.Context()); err != nil {
		h.fail(w, r, err)
		return
	}
	if len(rels) == 0 {
		h.fail(w, r, missing())
		return
	}
	created, updated := rels[0].At, rels[0].At
	for _, rel := range rels[1:] {
		if rel.At.Before(created) {
			created = rel.At
		}
		if rel.At.After(updated) {
			updated = rel.At
		}
	}

	writeJSON(w, r, http.StatusOK, map[string]any{
		"namespace": map[string]string{"name": ns}, "name": name,
		"created_at": created.UTC().Format(time.RFC3339Nano),
		"updated_at": updated.UTC().Format(time.RFC3339Nano),
	})
}

func pagination(r *http.Request, count int) (offset, limit int, err error) {
	offset, limit = 0, 100
	if v := r.URL.Query().Get("offset"); v != "" {
		offset, err = strconv.Atoi(v)
		if err != nil || offset < 0 || offset > 100000 {
			return 0, 0, apierror.New(http.StatusBadRequest, "invalid offset")
		}
	}
	if v := r.URL.Query().Get("limit"); v != "" {
		limit, err = strconv.Atoi(v)
		if err != nil || limit < 1 || limit > 100 {
			return 0, 0, apierror.New(http.StatusBadRequest, "invalid limit")
		}
	}
	return min(offset, count), limit, nil
}

func (h handler) versions(w http.ResponseWriter, r *http.Request, ns, name string) {
	if !h.checkIdentity(w, r, ns, name) || !h.resolution(w, r) {
		return
	}
	list, err := h.versionList(r, ns, name)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	offset, limit, err := pagination(r, list.count)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	end := min(offset+limit, list.count)
	listed, err := list.page(r.Context(), offset, end)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	data := make([]map[string]string, 0, len(listed))
	for _, v := range listed {
		data = append(data, map[string]string{"version": v})
	}
	var next *string
	if end < list.count {
		v := "/artifactory/api/ansible/" + url.PathEscape(pkgroute.RequestFrom(r).Repo.Key) +
			"/api/v3/collections/" + ns + "/" + name + "/versions/?limit=" +
			strconv.Itoa(limit) + "&offset=" + strconv.Itoa(end)
		next = &v
	}
	if err := list.finish(r.Context()); err != nil {
		h.fail(w, r, err)
		return
	}

	writeJSON(w, r, http.StatusOK, map[string]any{
		"meta":  map[string]int{"count": list.count},
		"links": map[string]any{"next": next, "previous": nil}, "data": data,
	})
}

func (h handler) version(w http.ResponseWriter, r *http.Request, ns, name, version string) {
	if !h.checkIdentity(w, r, ns, name) {
		return
	}
	if !ansiblefmt.ValidVersion(version) {
		h.fail(w, r, apierror.New(http.StatusBadRequest, "invalid collection version"))
		return
	}
	if !h.resolution(w, r) {
		return
	}
	rel, err := h.find(r, ns, name, version, "")
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if err := rel.finish(r.Context()); err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, versionJSON(r, rel.Meta))
}

// find returns the release of version, from the member a download of the
// artifact at download would serve it from when download is set, or from
// the first member that lists it.
func (h handler) find(r *http.Request, ns, name, version, download string) (release, error) {
	catalog, err := h.releases(r, ns, name, download)
	rels := catalog.items
	if err != nil {
		return release{}, err
	}
	for _, rel := range rels {
		if rel.Meta.Version == version {
			rel.finish = catalog.finish
			return rel, nil
		}
	}
	if err := catalog.finish(r.Context()); err != nil {
		return release{}, err
	}
	return release{}, missing()
}

func base(r *http.Request) string {
	return strings.TrimRight(baseurl.From(r.Context()), "/") +
		"/artifactory/api/ansible/" + url.PathEscape(pkgroute.RequestFrom(r).Repo.Key)
}

func versionJSON(r *http.Request, m ansiblefmt.Metadata) map[string]any {
	artifact := base(r) + "/api/v3/plugin/ansible/content/published/collections/artifacts/" +
		url.PathEscape(m.Namespace+"-"+m.Name+"-"+m.Version+".tar.gz")
	href := "/artifactory/api/ansible/" + url.PathEscape(pkgroute.RequestFrom(r).Repo.Key) +
		"/api/v3/collections/" + m.Namespace + "/" + m.Name + "/versions/" + m.Version + "/"
	deps := m.Dependencies
	if deps == nil {
		deps = map[string]string{}
	}
	return map[string]any{
		"namespace":  map[string]string{"name": m.Namespace},
		"collection": map[string]string{"name": m.Name},
		"version":    m.Version, "href": href, "download_url": artifact,
		"artifact":   map[string]string{"sha256": m.SHA256},
		"metadata":   map[string]any{"dependencies": deps, "description": m.Description},
		"signatures": []any{},
	}
}

func parseArtifactName(v string) (ns, name, version string, ok bool) {
	if !strings.HasSuffix(v, ".tar.gz") {
		return "", "", "", false
	}
	parts := strings.Split(strings.TrimSuffix(v, ".tar.gz"), "-")
	if len(parts) < 3 || !validIdentity(parts[0], parts[1]) {
		return "", "", "", false
	}
	version = strings.Join(parts[2:], "-")
	return parts[0], parts[1], version, ansiblefmt.ValidVersion(version)
}

func (h handler) artifact(w http.ResponseWriter, r *http.Request, file string) {
	ns, name, version, ok := parseArtifactName(file)
	if !ok {
		h.fail(w, r, apierror.New(http.StatusBadRequest, "invalid collection artifact"))
		return
	}
	path := ansiblefmt.Path(ns, name, version)
	if !h.requireRead(w, r, path, false) {
		return
	}
	// The policy's own 404 and message, not "Could not find resource",
	// whether the release exists or not (RTDEV-47144 fixed a refused download
	// answering a plain 404): a local repository's blackout or patterns, or a
	// virtual repository's own patterns. A remote repository's are its read's.
	if err := h.k.CheckDownload(r, path); err != nil {
		h.fail(w, r, err)
		return
	}
	rel, err := h.find(r, ns, name, version, path)
	if err != nil {
		h.fail(w, r, pkgroute.FillRefusedAt(err, path))
		return
	}
	if pkgroute.RequestFrom(rel.Req).Repo.Class == repo.Remote {
		h.remoteArtifact(w, r, rel)
		return
	}
	if err := rel.finish(r.Context()); err != nil {
		h.fail(w, r, err)
		return
	}
	h.k.ServeItem(w, rel.Req, path)
}

// publishTarget returns the request a publish to r's repository stores
// with: r itself for a local or federated repository, or, for a virtual
// repository, a member request for its default deployment repository, a
// local or federated repository (virtual.DeployTarget). JFrog's Ansible
// Repositories page publishes with ansible-galaxy collection publish -s
// .../api/ansible/ansible-virtual, and 7.x deploys through a virtual
// repository to that repository, answering 405 with Allow: GET without one
// before it checks any permission (UploadServiceUtils.getTargetRepository
// 248-261, 7.161.26; decision 0008, R6). A remote repository takes no
// publish.
func (h handler) publishTarget(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	var err error
	target := r
	switch v := pkgroute.RequestFrom(r).Repo; v.Class {
	case repo.Local, repo.Federated:
	case repo.Virtual:
		var c repo.Config
		c, err = virtual.DeployTarget(r.Context(), h.k.DB().Repos(), v)
		switch {
		case errors.Is(err, virtual.ErrNoDeployTarget):
			err = itemkit.NoDeployTarget(v.Key)
		case err == nil:
			target, err = h.k.MemberRequest(r, c)
		default:
			err = fmt.Errorf("ansible: %w", err)
		}
	default:
		err = apierror.New(http.StatusMethodNotAllowed,
			"collection publish requires a local or federated repository")
	}
	if err != nil {
		h.k.Error(w, r, err)
		return nil, false
	}
	return target, true
}

// publish stores a collection in the repository publishTarget names, on
// whose collections folder the caller needs Write. The task URL it answers
// stays the request's own repository's, so ansible-galaxy polls the import
// through the virtual repository it published to (importTask).
func (h handler) publish(w http.ResponseWriter, r *http.Request) {
	middleware.ContentBody(r)
	r.Body = http.MaxBytesReader(w, r.Body, 2*ansiblefmt.MaxArchiveBytes+maxPageBytes)
	target, ok := h.publishTarget(w, r)
	if !ok {
		return
	}
	if !h.k.RequireFolder(w, target, "collections", api.ActionWrite) {
		return
	}
	f, err := h.k.ReadFormLimited(target, "file", ansiblefmt.MaxArchiveBytes)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if expected := f.Fields.Get("sha256"); expected == "" ||
		!strings.EqualFold(expected, f.File.Digests.SHA256) {
		h.fail(w, r, apierror.New(http.StatusBadRequest, "collection checksum mismatch"))
		return
	}
	rc, _, err := h.k.Blobs().Open(r.Context(), f.File.Digests.SHA256)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	meta, readErr := ansiblefmt.ReadArchive(rc, f.File.Size)
	closeErr := rc.Close()
	if readErr != nil || closeErr != nil {
		h.fail(w, r, apierror.New(http.StatusBadRequest, "invalid collection archive"))
		return
	}
	path := ansiblefmt.Path(meta.Namespace, meta.Name, meta.Version)
	if _, err := h.k.StoreNew(
		target,
		path,
		f.File,
		nil,
		kernel.Checksums{SHA256: meta.SHA256},
		func() error {
			return apierror.New(http.StatusConflict, "collection version already exists")
		},
	); err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(
		w,
		r,
		http.StatusCreated,
		map[string]string{
			"task": base(r) + "/api/v3/imports/collections/" + f.File.Digests.SHA256 + "/",
		},
	)
}

// importTask answers the import task of a published collection, task
// being its SHA-256, once the collection is stored in the repository a
// publish to the request's repository stores in (publishTarget): a virtual
// repository answers for its default deployment repository's collections,
// with Read asked there, so ansible-galaxy polls the task through the
// virtual repository it published to. A virtual repository without one,
// and a remote repository, hold no task.
func (h handler) importTask(w http.ResponseWriter, r *http.Request, task string) {
	if len(task) != 64 {
		h.fail(w, r, missing())
		return
	}
	target := r
	if v := pkgroute.RequestFrom(r).Repo; v.Class == repo.Virtual {
		c, err := virtual.DeployTarget(r.Context(), h.k.DB().Repos(), v)
		if err == nil {
			target, err = h.k.MemberRequest(r, c)
		}
		if errors.Is(err, virtual.ErrNoDeployTarget) {
			err = missing()
		}
		if err != nil {
			h.fail(w, r, err)
			return
		}
	}
	items, _, err := h.k.DB().Items().FindByChecksum(r.Context(),
		kernel.Checksums{SHA256: task}, kernel.Page{Limit: kernel.MaxLimit})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	for _, it := range items {
		if it.RepoKey == pkgroute.RequestFrom(target).Repo.Key && !it.Cached &&
			h.k.Can(target, it.FullPath(), api.ActionRead) {
			if _, _, _, ok := ansiblefmt.ParsePath(it.FullPath()); ok {
				writeJSON(w, r, http.StatusOK, map[string]any{
					"state": "completed", "finished_at": it.Updated.UTC().Format(time.RFC3339Nano),
					"messages": []any{},
				})
				return
			}
		}
	}
	h.fail(w, r, missing())
}

// remoteRelease is the small part of a Galaxy v3 version document needed by
// the client and source policy. Unknown fields are deliberately ignored.
type remoteRelease struct {
	finish    func(context.Context) error
	Version   string `json:"version"`
	Namespace struct {
		Name string `json:"name"`
	} `json:"namespace"`
	Collection struct {
		Name string `json:"name"`
	} `json:"collection"`
	DownloadURL string `json:"download_url"`
	Artifact    struct {
		SHA256 string `json:"sha256"`
	} `json:"artifact"`
	Metadata struct {
		Dependencies map[string]string `json:"dependencies"`
		Description  string            `json:"description"`
	} `json:"metadata"`
}

func upstreamBase(c repo.Config) string {
	base := strings.TrimRight(c.URL, "/")
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return ""
	}
	switch {
	case strings.HasSuffix(u.Path, "/api/v3"),
		strings.HasSuffix(u.Path, "/api/v3/plugin/ansible/content/published"):
		return base
	case u.Host == "galaxy.ansible.com" && (u.Path == "" || u.Path == "/api"):
		return strings.TrimSuffix(base, "/api") + "/api/v3/plugin/ansible/content/published"
	default:
		return base + "/api/v3"
	}
}

// remoteJSON reads one Galaxy metadata page of a remote repository. Only
// the blackout refuses it: a listing keeps a release whose archive the
// patterns reject (R3) and resolution metadata is not refused by them
// (R2a), and a download's lookups check the blackout alone (R4), naming
// the archive the download serves, download, when it is set.
func (h handler) remoteJSON(
	r *http.Request,
	path, cachePath, permissionPath, download string,
	validate func([]byte) error,
) (source.Result, error) {
	base := upstreamBase(pkgroute.RequestFrom(r).Repo)
	if base == "" {
		return source.Result{}, source.ErrInvalidRequest
	}
	resource := source.Resource{
		Kind:                 source.ResourceKindMetadata,
		Path:                 cachePath,
		Method:               http.MethodGet,
		ExternalURL:          base + path,
		Variant:              "ansible-galaxy-v3",
		PermissionFolder:     true,
		PermissionPath:       permissionPath,
		PolicyPath:           download,
		BlackoutOnly:         true,
		ExpectedContentTypes: []string{"application/json"},
		ValidateMetadata: func(_ context.Context, reader io.ReadSeeker, size int64, _ source.MetadataResponse) error {
			if size < 0 || size > maxPageBytes {
				return source.ErrInvalidResult
			}
			data, err := io.ReadAll(io.LimitReader(reader, maxPageBytes+1))
			if err != nil || len(data) > maxPageBytes {
				return source.ErrInvalidResult
			}
			return validate(data)
		},
	}
	result, err := h.k.Read(r, resource)
	if err != nil {
		return source.Result{}, fmt.Errorf("ansible: remote metadata: %w", err)
	}
	if result.Stream == nil {
		return source.Result{}, source.ErrInvalidResult
	}
	defer result.Stream.Body.Close()
	data, err := pkgroute.ReadServed(
		r.Context(),
		result.Stream.Body,
		maxPageBytes,
		source.ErrInvalidResult,
	)
	if err != nil {
		return source.Result{}, err //nolint:wrapcheck // ReadServed's answer: the route's or a storage fault
	}
	if len(data) > maxPageBytes {
		return source.Result{}, source.ErrInvalidResult
	}
	if err := validate(data); err != nil {
		return source.Result{}, err
	}
	if result.Revalidate != nil {
		if err := result.Revalidate(r.Context()); err != nil {
			return source.Result{}, fmt.Errorf("ansible: remote authority: %w", err)
		}
	}
	modified := result.Stream.Modified
	if modified.IsZero() {
		modified = time.Now().UTC()
	} // A missing upstream timestamp must never pin the client's version cache forever.
	result.Stream.Modified = modified
	return result, nil
}

func (h handler) remoteVersion(
	r *http.Request,
	ns, name, version, download string,
) (remoteRelease, error) {
	path := "/collections/" + ns + "/" + name + "/versions/" + version + "/"
	permissionPath := "collections/" + ns + "/" + name
	var release remoteRelease
	validate := func(data []byte) error {
		if json.Unmarshal(data, &release) != nil || release.Version != version ||
			release.Namespace.Name != ns || release.Collection.Name != name ||
			len(release.Artifact.SHA256) != 64 || release.DownloadURL == "" {
			return source.ErrInvalidResult
		}
		if _, err := hex.DecodeString(release.Artifact.SHA256); err != nil {
			return source.ErrInvalidResult
		}
		u, err := url.Parse(release.DownloadURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
			u.User != nil ||
			u.Fragment != "" {
			return source.ErrInvalidResult
		}
		if !ansiblefmt.ValidDependencies(release.Metadata.Dependencies) {
			return source.ErrInvalidResult
		}
		return nil
	}
	result, err := h.remoteJSON(
		r,
		path,
		permissionPath+"/versions/"+version,
		permissionPath,
		download,
		validate,
	)
	if err != nil {
		return remoteRelease{}, err
	}
	// The archive's Read permission alone: the version is listed when the
	// patterns reject its archive, whose own read is refused (R3).
	release.finish = func(ctx context.Context) error {
		if err := result.Revalidate(ctx); err != nil {
			return fmt.Errorf("ansible: version source authority: %w", err)
		}
		if err := result.CheckPermission(ctx, ansiblefmt.Path(ns, name, version)); err != nil {
			return fmt.Errorf("ansible: version read authority: %w", err)
		}
		return nil
	}
	if err := release.finish(r.Context()); err != nil {
		return remoteRelease{}, err
	}
	return release, nil
}

// Remote pagination is bounded and every continuation must remain on the same
// collection endpoint. A malicious next URL cannot broaden the source request.
func (h handler) remoteVersions(r *http.Request, ns, name, download string) (catalog, error) {
	root := "/collections/" + ns + "/" + name + "/versions/"
	next := root + "?limit=100&offset=0"
	permissionPath := "collections/" + ns + "/" + name
	seen := map[string]bool{}
	seenVersion := map[string]bool{}
	var out catalog
	for page := 0; next != ""; page++ {
		if page >= 100 || seen[next] {
			return catalog{}, source.ErrInvalidResult
		}
		seen[next] = true
		var doc struct {
			Data []struct {
				Version string `json:"version"`
			} `json:"data"`
			Links struct {
				Next *string `json:"next"`
			} `json:"links"`
		}
		validate := func(data []byte) error {
			if json.Unmarshal(data, &doc) != nil || doc.Data == nil || len(doc.Data) > 100 {
				return source.ErrInvalidResult
			}
			for _, v := range doc.Data {
				if !ansiblefmt.ValidVersion(v.Version) {
					return source.ErrInvalidResult
				}
			}
			return nil
		}
		result, err := h.remoteJSON(
			r,
			next,
			permissionPath+"/versions/list/"+strconv.Itoa(page),
			permissionPath,
			download,
			validate,
		)
		if err != nil {
			return catalog{}, err
		}
		out.checks = append(out.checks, result.Revalidate)
		for _, v := range doc.Data {
			if seenVersion[v.Version] {
				return catalog{}, source.ErrInvalidResult
			}
			seenVersion[v.Version] = true
			if !h.k.Can(r, ansiblefmt.Path(ns, name, v.Version), api.ActionRead) {
				continue
			}
			if err := result.CheckPermission(
				r.Context(),
				ansiblefmt.Path(ns, name, v.Version),
			); err != nil {
				return catalog{}, fmt.Errorf("ansible: listed version authority: %w", err)
			}
			info, err := h.remoteVersion(r, ns, name, v.Version, download)
			if err != nil {
				return catalog{}, err
			}
			out.checks = append(out.checks, info.finish)
			out.items = append(out.items, release{Meta: ansiblefmt.Metadata{
				Namespace: ns, Name: name, Version: v.Version,
				SHA256: info.Artifact.SHA256, Dependencies: info.Metadata.Dependencies,
				Description: info.Metadata.Description,
			}, Req: r, At: result.Stream.Modified})
		}
		next = ""
		if doc.Links.Next != nil && *doc.Links.Next != "" {
			base, err := url.Parse(upstreamBase(pkgroute.RequestFrom(r).Repo) + root)
			if err != nil {
				return catalog{}, source.ErrInvalidResult
			}
			ref, err := url.Parse(*doc.Links.Next)
			if err != nil {
				return catalog{}, source.ErrInvalidResult
			}
			target := base.ResolveReference(ref)
			if target.Scheme != base.Scheme || target.Host != base.Host || target.User != nil ||
				target.Fragment != "" ||
				target.Path != base.Path {
				return catalog{}, source.ErrInvalidResult
			}
			next = root + "?" + target.RawQuery
		}
	}
	return out, nil
}

func (h handler) remoteArtifact(w http.ResponseWriter, r *http.Request, rel release) {
	m := rel.Meta
	info, err := h.remoteVersion(rel.Req, m.Namespace, m.Name, m.Version,
		ansiblefmt.Path(m.Namespace, m.Name, m.Version))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	resource := source.Resource{
		Kind: source.ResourceKindArtifact, Path: ansiblefmt.Path(m.Namespace, m.Name, m.Version),
		Method: r.Method, ExternalURL: info.DownloadURL,
		Checksums: kernel.Checksums{SHA256: m.SHA256}, Variant: "ansible-collection-archive-v1",
		Validate: func(_ context.Context, reader io.ReadSeeker, size int64) error {
			got, err := ansiblefmt.ReadArchive(reader, size)
			if err != nil || got.Namespace != m.Namespace || got.Name != m.Name ||
				got.Version != m.Version ||
				!maps.Equal(got.Dependencies, m.Dependencies) {
				return source.ErrInvalidResult
			}
			return nil
		},
	}
	result, err := h.k.Read(rel.Req, resource)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	artifactCheck := result.Revalidate
	result.Revalidate = func(ctx context.Context) error {
		if err := rel.finish(ctx); err != nil {
			return err
		}
		if err := info.finish(ctx); err != nil {
			return err
		}
		if artifactCheck != nil {
			return artifactCheck(ctx)
		}
		return nil
	}
	h.k.ServeResult(w, r, result)
}
