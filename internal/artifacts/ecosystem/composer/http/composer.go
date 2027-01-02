package composerhttp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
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
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/composer"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/baseurl"
)

// Options configures the Composer protocol. Blobs opens the stored archives
// the hosted catalogs are read from; without it a local or federated
// repository's catalogs, archives and reindex answer 501. RemoteSources
// serves remote repositories and fetches through them; nil leaves the
// remote class without a source, so a remote repository answers 501.
type Options struct {
	Blobs         blob.Store
	RemoteSources *source.Service
}
type handler struct {
	k     *pkgroute.Kit
	blobs blob.Store
}
type virtualSource struct{}

func (virtualSource) Item(
	context.Context,
	pkgroute.Store,
	repo.Config,
	string,
) (pkgroute.Found, error) {
	return pkgroute.Found{}, source.ErrUnsupported
}

// Protocol returns the Composer protocol for the router kit, under
// /artifactory/api/composer/{repoKey}: GET and HEAD of packages.json, of a
// package's Composer 2 metadata (p2/<vendor>/<package>.json, and
// p2/<vendor>/<package>~dev.json for development versions) and of an
// archive (dist/<vendor>/<package>/<version>.zip), and POST of reindex,
// which needs Manage and verifies a local or federated repository's stored
// archives. A key with the -cache suffix names a remote's cache, which
// answers without contacting the upstream. Local and federated
// repositories are served from their stored archives, virtual ones from
// their members in order, and remote ones through o.RemoteSources when it
// is set; a class without a source answers 501. The virtual class's source
// supports no single-item lookup, because the protocol reads a virtual
// repository's members itself.
func Protocol(o Options) pkgroute.Protocol {
	sources := map[repo.Class]pkgroute.Source{
		repo.Local:     pkgroute.Local{},
		repo.Federated: pkgroute.Local{},
		repo.Virtual:   virtualSource{},
	}
	if o.RemoteSources != nil {
		sources[repo.Remote] = pkgroute.Remote{Service: o.RemoteSources}
	}
	return pkgroute.Protocol{
		Name:         "composer",
		Types:        []repo.PackageType{repo.Composer},
		ErrorProfile: apierror.ProfileArtifactory,
		Resolve:      resolveKey,
		Sources:      sources,
		Routes: func(r chi.Router, k *pkgroute.Kit) {
			h := handler{k, o.Blobs}
			r.Get("/packages.json", h.root)
			r.Head("/packages.json", h.root)
			r.Get("/p2/*", h.p2)
			r.Head("/p2/*", h.p2)
			r.Get("/dist/*", h.dist)
			r.Head("/dist/*", h.dist)
			r.Post("/reindex", h.reindex)
		},
	}
}

func resolveKey(rel string) []pkgroute.Key {
	keys := pkgroute.FirstSegment(rel)
	if len(keys) == 0 {
		return nil
	}
	key, cached := model.ResolveRepoKey(keys[0].Key)
	keys[0].Key, keys[0].CacheOnly = key, cached
	return keys
}

type release struct {
	Name, Version, Path string
	Document            map[string]any
	Item                model.Item
	RemoteURL, SHA1     string
	Member              *http.Request
	revalidate          func(context.Context) error
}
type catalog map[string][]release

// checkBlackedOut refuses a blacked-out repository's metadata at the
// request path p, before anything is computed or read: 7.x ignores a
// blacked-out repository when it resolves and serves no download from it,
// and where it keeps Composer metadata is not documented, so the patterns
// do not refuse it ([I], R2a, #216). A virtual repository has no blackout.
func (h handler) checkBlackedOut(w http.ResponseWriter, r *http.Request, p string) bool {
	if err := h.k.CheckBlackedOut(r, p); err != nil {
		h.k.Error(w, r, err)
		return false
	}
	return true
}

// fail answers err from reading a package's metadata. A remote's policy
// refusal, which the revalidation of its metadata returns unmapped,
// answers with its own 404 and message (R4); other errors keep their
// answers.
func (h handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	if pkgroute.IsRefusal(err) {
		err = pkgroute.SourceError(err, false)
	}
	h.k.Error(w, r, err)
}

func (h handler) root(w http.ResponseWriter, r *http.Request) {
	if pkgroute.RequestFrom(r).Repo.Class == repo.Virtual {
		h.virtualRoot(w, r)
		return
	}
	if !h.k.RequireFolder(w, r, "", api.ActionRead) {
		return
	}
	if r.URL.RawQuery != "" {
		h.bad(w, r)
		return
	}
	if !h.checkBlackedOut(w, r, "packages.json") {
		return
	}
	q := pkgroute.RequestFrom(r)
	if q.Repo.Class == repo.Remote {
		if _, _, err := h.remoteRoot(r); err != nil {
			h.fail(w, r, err)
			return
		}
		respondJSON(
			w,
			r,
			map[string]any{
				"packages": map[string]any{},
				"metadata-url": "/artifactory/api/composer/" + url.PathEscape(
					publicKey(r),
				) + "/p2/%package%.json",
			},
		)
		return
	}
	cat, err := h.hosted(r)
	if err != nil {
		h.k.Error(w, r, err)
		return
	}
	// Composer 1 consumes the complete packages map. Composer 2 treats a
	// nonempty map together with metadata-url as provider data and expects
	// legacy uid fields, so give it the p2 discovery document alone.
	if strings.HasPrefix(r.UserAgent(), "Composer/1.") {
		all := map[string]map[string]map[string]any{}
		for name, releases := range cat {
			for _, rel := range releases {
				if all[name] == nil {
					all[name] = map[string]map[string]any{}
				}
				all[name][rel.Version] = rel.Document
			}
		}
		respondJSON(w, r, map[string]any{"packages": all})
		return
	}
	respondJSON(
		w,
		r,
		map[string]any{
			"packages": map[string]any{},
			"metadata-url": "/artifactory/api/composer/" + url.PathEscape(
				publicKey(r),
			) + "/p2/%package%.json",
		},
	)
}

// virtualRoot serves a virtual repository's packages.json, which names
// only where Composer 2 finds each package's p2 metadata: the local v1
// catalog is built only for hosted repositories, and v1 virtual is outside
// JFrog support. It is a document of the whole repository, so it asks the
// virtual repository's root gate (pkgroute.Kit.RequireRoot): a caller who
// may read the root of no member is refused, as gems' indexes and the
// LuaRocks manifest are (decision 0008, R3).
func (h handler) virtualRoot(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		h.bad(w, r)
		return
	}
	if !h.k.RequireRoot(w, r) {
		return
	}
	respondJSON(w, r, map[string]any{
		"packages":     map[string]any{},
		"metadata-url": "/artifactory/api/composer/" + url.PathEscape(publicKey(r)) + "/p2/%package%.json",
	})
}

func (h handler) p2(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		h.bad(w, r)
		return
	}
	name, dev, ok := parseP2(pkgroute.RequestFrom(r).Rest)
	if !ok {
		h.notFound(w, r)
		return
	}
	if !h.requireRead(w, r, name) {
		return
	}
	document := "p2/" + name + ".json"
	if dev {
		document = "p2/" + name + "~dev.json"
	}
	if !h.checkBlackedOut(w, r, document) {
		return
	}
	if pkgroute.RequestFrom(r).Repo.Class == repo.Virtual {
		h.virtualP2(w, r, name, document, dev)
		return
	}
	releases, err := h.lookup(r, name)
	if err != nil {
		if errors.Is(err, kernel.ErrNotFound) {
			h.notFound(w, r)
			return
		}
		h.fail(w, r, err)
		return
	}
	entries := p2Entries(releases, dev)
	if len(entries) == 0 {
		h.notFound(w, r)
		return
	}
	for _, rel := range releases {
		if rel.revalidate != nil {
			if err := rel.revalidate(r.Context()); err != nil {
				h.k.Error(w, r, pkgroute.SourceError(err, false))
				return
			}
		}
	}
	respondJSON(w, r, map[string]any{"packages": map[string]any{name: entries}})
}

// virtualP2 serves a virtual repository's p2 document, the union of its
// members' releases (virtualLookup), kept for the virtual repository's
// virtualRetrievalCachePeriodSecs (pkgroute.Kit.Merged, decision 0008 R8).
// Of the seven formats ADP-01 and ADP-05 moved onto the shared walk,
// 7.161.26 keeps a merged-metadata period for Composer alone: its UI saves
// one for a Composer virtual (RepoConfigDescriptorBuilder.
// populateVirtualComposerDescriptor 897-903, ComposerTypeSpecificConfigModel
// 38), which VirtualRepo.isCachedResourceExpired 658-669 reads. Which of
// Composer's documents 7.x keeps under it is closed code; p2 is the one
// merged from the members, so it is the one kept [I]. A member's remote
// metadata is rechecked (revalidate) when the document is built, not on a
// hit, as 7.x serves a kept document without asking its members.
func (h handler) virtualP2(w http.ResponseWriter, r *http.Request, name, document string, dev bool) {
	e, err := h.k.Merged(r, "", document, func(r *http.Request) (virtual.Entry, error) {
		releases, err := h.virtualLookup(r, name)
		if err != nil {
			return virtual.Entry{}, err
		}
		entries := p2Entries(releases, dev)
		if len(entries) == 0 {
			return virtual.Entry{}, kernel.ErrNotFound
		}
		for _, rel := range releases {
			if rel.revalidate != nil {
				if err := rel.revalidate(r.Context()); err != nil {
					return virtual.Entry{}, pkgroute.SourceError(err, false) //nolint:wrapcheck // the protocol's answer
				}
			}
		}
		body, err := json.Marshal(map[string]any{"packages": map[string]any{name: entries}})
		return virtual.Entry{Body: body}, err //nolint:wrapcheck // a map of JSON documents always marshals
	})
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		h.notFound(w, r)
	case err != nil:
		h.fail(w, r, err)
	default:
		respondBody(w, r, e.Body)
	}
}

// p2Entries is the documents of releases a p2 document lists: the
// development versions for p2/<name>~dev.json, the others for
// p2/<name>.json.
func p2Entries(releases []release, dev bool) []map[string]any {
	entries := []map[string]any{}
	for _, rel := range releases {
		isDev := strings.HasPrefix(rel.Version, "dev-") || strings.HasSuffix(rel.Version, "-dev")
		if isDev == dev {
			entries = append(entries, rel.Document)
		}
	}
	return entries
}

func parseP2(rest string) (string, bool, bool) {
	if !strings.HasPrefix(rest, "p2/") || !strings.HasSuffix(rest, ".json") {
		return "", false, false
	}
	value := strings.TrimSuffix(strings.TrimPrefix(rest, "p2/"), ".json")
	name, err := url.PathUnescape(value)
	if err != nil || strings.Contains(name, "%") || strings.Contains(name, "//") {
		return "", false, false
	}
	dev := strings.HasSuffix(name, "~dev")
	name = strings.TrimSuffix(name, "~dev")
	return name, dev, composer.ValidName(name)
}

func (h handler) lookup(r *http.Request, name string) ([]release, error) {
	q := pkgroute.RequestFrom(r)
	switch q.Repo.Class {
	case repo.Local, repo.Federated:
		cat, err := h.hosted(r)
		return cat[name], err
	case repo.Remote:
		return h.remoteP2(r, name)
	case repo.Virtual:
		return h.virtualLookup(r, name)
	}
	return nil, source.ErrUnsupported
}

// requireRead refuses a caller who may not read the package folder in the
// request's repository, before anything is looked up (DV-057). A virtual
// repository has no permission target of its own: each member decides Read
// on what it serves, and a member the caller may not read is not found, so
// a caller who may read only the members is served and one who may read
// none gets the protocol's not-found (decision 0008, R3 and R10).
func (h handler) requireRead(w http.ResponseWriter, r *http.Request, folder string) bool {
	return pkgroute.RequestFrom(r).Repo.Class == repo.Virtual ||
		h.k.RequireFolder(w, r, folder, api.ActionRead)
}

// virtualLookup merges the releases of name that a virtual repository's
// members list (composer.Releases) through the package handlers' walk:
// nested virtual repositories flattened, cycles and duplicates skipped, and
// a member that is blacked out, that the caller may read nothing in, whose
// read misses or is refused, or whose upstream fails passed over (decision
// 0008, R1 to R3), a fault among them with a warning in the log
// (pkgroute.Kit.WarnPassedOver) [I]. Composer keeps no metadata at a
// documented path, so only a member's blackout refuses it ([I], R2a). Each
// version is kept from the first member in the walk that lists it, which
// records it as the member its dist comes from.
func (h handler) virtualLookup(r *http.Request, name string) ([]release, error) {
	parts, err := pkgroute.Collect(h.k, r, "", func(mr *http.Request) ([]release, error) {
		found, err := h.memberLookup(r, mr, name)
		h.k.WarnPassedOver(mr, err)
		return found, err
	})
	if err != nil {
		return nil, err //nolint:wrapcheck // the kit's answer or a member's fault, as it is
	}
	merged, _ := composer.Releases[release]{
		Version: func(rel release) string { return rel.Version },
	}.Merge(r.Context(), parts)
	if len(merged) == 0 {
		return nil, kernel.ErrNotFound
	}
	return merged, nil
}

// memberLookup returns the releases of name in member, a member request of
// virtual request r, under r's distribution URLs, or none when the caller
// may not read the package there or the member lacks it.
func (h handler) memberLookup(r, member *http.Request, name string) ([]release, error) {
	if !h.k.CanFolder(member, name, api.ActionRead) {
		return nil, nil
	}
	found, err := h.lookup(member, name)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for i := range found {
		found[i].Member = member
		found[i].Document["dist"] = distDocument(r, name, found[i].Version, found[i].SHA1)
	}
	return found, nil
}

func (h handler) hosted(r *http.Request) (catalog, error) {
	if h.blobs == nil {
		return nil, apierror.ErrNotImplemented
	}
	q := pkgroute.RequestFrom(r)
	cat := catalog{}
	items, cursor, err := h.k.DB().
		Items().
		Descendants(r.Context(), q.Repo.Key, false, "", kernel.Page{Limit: 500})
	for err == nil {
		for _, it := range items {
			if it.Folder || !strings.HasSuffix(it.FullPath(), ".zip") {
				continue
			}
			if !h.k.Can(r, it.FullPath(), api.ActionRead) {
				continue
			}
			props, e := h.k.DB().Items().Properties(r.Context(), it.ID)
			if e != nil {
				return nil, fmt.Errorf("composer item properties %s: %w", it.FullPath(), e)
			}
			version := ""
			if len(props["composer.version"]) == 1 {
				version = props["composer.version"][0]
			}
			body, info, e := h.blobs.Open(r.Context(), it.Actual.SHA256)
			if e != nil {
				return nil, fmt.Errorf("open composer archive %s: %w", it.FullPath(), e)
			}
			pkg, e := composer.ParseArchive(r.Context(), body, info.Size, version)
			_ = body.Close()
			if e != nil || !composer.HostedPath(it.FullPath(), pkg.Name) {
				return nil, apierror.New(
					http.StatusBadGateway,
					"stored Composer archive is invalid",
				)
			}
			if !h.k.CanFolder(r, pkg.Name, api.ActionRead) {
				continue
			}
			doc := pkg.Document()
			doc["dist"] = distDocument(r, pkg.Name, pkg.Version, it.Actual.SHA1)
			cat[pkg.Name] = append(
				cat[pkg.Name],
				release{
					Name:     pkg.Name,
					Version:  pkg.Version,
					Path:     it.FullPath(),
					Document: doc,
					Item:     it,
					SHA1:     it.Actual.SHA1,
				},
			)
		}
		if cursor == "" {
			break
		}
		items, cursor, err = h.k.DB().
			Items().
			Descendants(r.Context(), q.Repo.Key, false, "", kernel.Page{Limit: 500, After: cursor})
	}
	if err != nil {
		return nil, fmt.Errorf("list composer items: %w", err)
	}
	for name := range cat {
		sort.Slice(
			cat[name],
			func(i, j int) bool { return cat[name][i].Version > cat[name][j].Version },
		)
	}
	return cat, nil
}

func distDocument(r *http.Request, name, version, sha1 string) map[string]any {
	return map[string]any{
		"type": "zip",
		"url": virtual.APIBase(baseurl.From(r.Context()), "composer", url.PathEscape(publicKey(r))) +
			"/dist/" + name + "/" + url.PathEscape(version) + ".zip",
		"shasum": sha1,
	}
}

func publicKey(r *http.Request) string {
	q := pkgroute.RequestFrom(r)
	if q.CacheOnly {
		return q.Repo.Key + model.CacheSuffix
	}
	return q.Repo.Key
}

func (h handler) dist(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		h.bad(w, r)
		return
	}
	name, version, ok := parseDist(pkgroute.RequestFrom(r).Rest)
	if !ok {
		h.notFound(w, r)
		return
	}
	if !h.requireRead(w, r, name) {
		return
	}
	switch pkgroute.RequestFrom(r).Repo.Class {
	case repo.Virtual:
		h.virtualDist(w, r, name, version)
		return
	case repo.Remote:
		// The archive's own path, before the metadata it is found through
		// is read, so the refusal names the archive (R10).
		if err := h.k.CheckDocument(r, name+"/"+version+".zip"); err != nil {
			h.k.Error(w, r, err)
			return
		}
	}
	releases, err := h.lookup(r, name)
	if err != nil {
		// requireRead asked only for something below the package. A caller
		// who may not read this archive gets the 404 of a version the
		// metadata does not show them, not the right its fill lacks.
		archive := name + "/" + version + ".zip"
		if errors.Is(err, kernel.ErrNotFound) ||
			pkgroute.IsFillRefusal(err) && !h.k.Can(r, archive, api.ActionRead) {
			h.notFound(w, r)
			return
		}
		h.fail(w, r, pkgroute.FillRefusedAt(err, archive))
		return
	}
	for _, rel := range releases {
		if rel.Version == version {
			h.serveDist(w, r, rel)
			return
		}
	}
	h.notFound(w, r)
}

// virtualDist serves version's archive from the first member in the walk
// that lists the version, the member the virtual repository's p2 took it
// from (virtualLookup), so a version only a later member holds is served
// from that member. A member whose own policy refuses the archive is passed
// over for the next member that lists the version, as 7.x ignores a
// blacked-out member and passes over one that cannot serve the file (R5);
// the virtual repository's own patterns refuse it with "No repository found
// to serve the request". A later member is read only once no earlier one
// serves the version.
func (h handler) virtualDist(w http.ResponseWriter, r *http.Request, name, version string) {
	members, err := h.k.MergeMembers(r, "")
	if err != nil {
		h.k.Error(w, r, err)
		return
	}
	for _, member := range members {
		found, err := h.memberLookup(r, member, name)
		h.k.WarnPassedOver(member, err)
		if pkgroute.PassedOver(err) {
			continue
		}
		if err != nil {
			h.fail(w, r, err)
			return
		}
		i := slices.IndexFunc(found, func(rel release) bool { return rel.Version == version })
		if i < 0 {
			continue
		}
		if err := h.k.CheckDocument(member, found[i].Path); err != nil {
			if pkgroute.IsRefusal(err) {
				h.k.Error(w, r, err)
				return
			}
			continue
		}
		h.serveDist(w, member, found[i])
		return
	}
	h.notFound(w, r)
}

// serveDist serves rel's archive from the repository of r, the request
// rel was listed through.
func (h handler) serveDist(w http.ResponseWriter, r *http.Request, rel release) {
	if rel.revalidate != nil {
		if err := rel.revalidate(r.Context()); err != nil {
			h.k.Error(w, r, pkgroute.SourceError(err, false))
			return
		}
	}
	if pkgroute.RequestFrom(r).Repo.Class == repo.Remote {
		h.remoteDist(w, r, rel)
		return
	}
	if !h.k.Can(r, rel.Path, api.ActionRead) {
		h.k.Error(w, r, apierror.New(http.StatusForbidden, "Composer archive read denied"))
		return
	}
	h.k.ServeFound(w, r, pkgroute.Found{Repo: pkgroute.RequestFrom(r).Repo, Item: rel.Item})
}

func parseDist(rest string) (string, string, bool) {
	if !strings.HasPrefix(rest, "dist/") || !strings.HasSuffix(rest, ".zip") {
		return "", "", false
	}
	parts := strings.Split(strings.TrimSuffix(strings.TrimPrefix(rest, "dist/"), ".zip"), "/")
	if len(parts) != 3 {
		return "", "", false
	}
	for i := range parts {
		value, err := url.PathUnescape(parts[i])
		if err != nil || strings.Contains(value, "/") || strings.Contains(value, "%") {
			return "", "", false
		}
		parts[i] = value
	}
	name := parts[0] + "/" + parts[1]
	return name, parts[2], composer.ValidName(name) && composer.ValidVersion(parts[2])
}

func (h handler) reindex(w http.ResponseWriter, r *http.Request) {
	q := pkgroute.RequestFrom(r)
	if q.Repo.Class != repo.Local && q.Repo.Class != repo.Federated {
		h.k.Error(
			w,
			r,
			apierror.New(http.StatusBadRequest, "Composer reindex requires hosted repository"),
		)
		return
	}
	if !h.k.RequireFolder(w, r, "", api.ActionManage) {
		return
	}
	if _, err := h.hosted(r); err != nil {
		h.k.Error(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, "Composer repository metadata verified.\n")
}

func (h handler) bad(w http.ResponseWriter, r *http.Request) {
	h.k.Error(w, r, apierror.New(http.StatusBadRequest, "invalid Composer request"))
}

func (h handler) notFound(w http.ResponseWriter, r *http.Request) {
	h.k.Error(w, r, apierror.New(http.StatusNotFound, "Composer package not found"))
}

func respondJSON(w http.ResponseWriter, r *http.Request, v any) {
	data, _ := json.Marshal(v)
	respondBody(w, r, data)
}

// respondBody answers the JSON document data.
func respondBody(w http.ResponseWriter, r *http.Request, data []byte) {
	digest := sha256.Sum256(data)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("ETag", fmt.Sprintf(`"%x"`, digest))
	w.Header().Set("Last-Modified", time.Now().UTC().Truncate(time.Second).Format(http.TimeFormat))
	itemkit.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
}
