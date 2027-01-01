package dockerhttp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
)

// registerListings registers the tags list and the catalogs (decision
// 0031). They read the layout alone, so they need no blob store.
func (g *Registry) registerListings() {
	if g.store == nil {
		return
	}
	g.handle(KindTags, http.MethodGet, g.listTags)
	g.handle(KindCatalog, http.MethodGet, g.catalog)
}

// listTags serves GET .../<name>/tags/list: the image's tags in the
// specification's order, a page of them with n and last. A blacked-out
// repository refuses it before the image is looked for (imageBlackedOut). It
// lists the tags whose folder the caller may read, and answers NAME_UNKNOWN to
// a caller who may read none, as 7.184.0 does (readsTag).
func (g *Registry) listTags(w http.ResponseWriter, r *http.Request, q Request) {
	if err := q.requireImage(r); err != nil {
		if permissionRefused(err) {
			err = nameUnknown(q)
		}
		g.writeErr(w, r, err)
		return
	}
	if imageBlackedOut(w, q) {
		return
	}
	pages := g.store.Items().DockerPages()
	d, _ := api.DeciderFrom(r.Context())
	found := false
	// The tags the caller may not read go before the page is cut, so that n
	// and last count the readable ones alone.
	open := func(_ context.Context, last string, batch int) names {
		src := layout.TagsAfter(pages, q.Repo.Key, q.Name, last, batch)
		return namedStream{next: func(ctx context.Context) (string, bool, error) {
			for {
				tag, ok, err := src.Next(ctx)
				if err != nil || !ok {
					return "", false, err //nolint:wrapcheck // the layout names itself
				}
				if readsPath(d, q.Repo, tagPath(q.Name, tag)) {
					found = true
					return tag, true, nil
				}
			}
		}}
	}
	page, err := readPage(r, open)
	if err == nil && !found {
		// Whether the image is known does not depend on the page asked for:
		// n=0 and a last past the end read no tag.
		found, err = g.readsTag(r.Context(), d, q.Repo, q.Name)
	}
	if err != nil {
		g.writeErr(w, r, err)
		return
	}
	if !found {
		Write(w, nameUnknown(q))
		return
	}
	name, _ := json.Marshal(q.addressed())
	g.writePage(w, r, `{"name":`+string(name)+`,"tags":`, page)
}

// readsTag reports whether d may read a tag of the image name in c, which
// makes the image known to a tags list. An image that holds manifests and no
// tag is known to a caller who reads the image itself. A caller who reads the
// first tag, as most do, costs one row.
func (g *Registry) readsTag(ctx context.Context, d api.Decider, c repo.Config, name string) (bool, error) {
	tags, tagged := layout.ProbeTags(g.store.Items().DockerPages(), c.Key, name, listBuffer), false
	for {
		tag, ok, err := tags.Next(ctx)
		if err != nil {
			return false, err //nolint:wrapcheck // the layout names itself
		}
		if !ok {
			break
		}
		if tagged = true; readsPath(d, c, tagPath(name, tag)) {
			return true, nil
		}
	}
	if tagged || !readsImage(d, c, name) {
		return false, nil
	}
	return tags.Found(ctx) //nolint:wrapcheck // the layout names itself
}

// catalog serves _catalog: the images of one repository by name, or with
// no repository those of every repository the registry serves, each as
// <repo>/<image> (decision 0003). A repository the caller can read nothing
// in is left out rather than refused, and so are folders whose names no
// client could pull. One the caller can read anything in lists every image,
// those outside the caller's paths included: 7.x treats the names as the
// repository's metadata, which "users whose access is scoped to a specific
// path" may view (docker-repositories, "Repository Metadata and
// Permissions"). The images themselves still need Read to pull.
func (g *Registry) catalog(w http.ResponseWriter, r *http.Request, q Request) {
	if !GrantsCatalog(r) {
		// A registry token lists only with registry:catalog:*, which the
		// challenge asks for; other credentials are filtered per image below.
		Write(w, Errorf(http.StatusUnauthorized, CodeUnauthorized,
			"the token does not grant registry:catalog:*"))
		return
	}
	repos := []repo.Config{q.Repo}
	if q.RepoKey == "" {
		var err error
		if repos, err = g.served(r); err != nil {
			g.writeErr(w, r, err)
			return
		}
	}
	var walks []*listingWalk
	for _, c := range repos {
		members, err := g.listingMembers(r, c)
		if err != nil {
			g.listingError(w, r, q, err)
			return
		}
		cq := q
		cq.Repo = c
		walks = append(walks, &listingWalk{g: g, r: r, q: cq, members: members, docs: map[string]*listingDocument{}})
	}
	open := func(ctx context.Context, last string, batch int) names {
		streams := make([]layout.NameStream, 0, len(walks))
		for _, s := range walks {
			prefix := ""
			if q.RepoKey == "" {
				prefix = s.q.Repo.Key + "/"
			}
			streams = append(streams, s.open(ctx, prefix, last, batch))
		}
		return layout.MergeNames(streams...)
	}
	for {
		page, err := readPage(r, open)
		if err != nil {
			g.listingError(w, r, q, err)
			return
		}
		changed := false
		for _, s := range walks {
			drop, err := s.fence(r.Context())
			if err != nil {
				g.listingError(w, r, q, err)
				return
			}
			changed = changed || drop
		}
		if changed {
			continue
		}
		g.writePage(w, r, `{"repositories":`, page)
		for _, s := range walks {
			s.used(r.Context())
		}
		return
	}
}

// Registry-wide catalogs keep remotes out: their upstream enumeration is
// available through the addressed remote, while virtuals expose readable members.
func (g *Registry) served(r *http.Request) ([]repo.Config, error) {
	all, err := g.store.Repos().List(r.Context(), port.RepoFilter{})
	if err != nil {
		return nil, fmt.Errorf("registry catalog repositories: %w", err)
	}
	return slices.DeleteFunc(all, func(c repo.Config) bool { return !Serves(c.PackageType) || c.Class == repo.Remote }), nil
}

// nextLink is the Link to the page of n names after last.
func nextLink(r *http.Request, n int, last string) string {
	next := url.Values{"n": {strconv.Itoa(n)}, "last": {last}}
	return "<" + r.URL.Path + "?" + next.Encode() + `>; rel="next"`
}

// addressed is the image's name as the client addressed it: on the
// repository path the repository key comes first, as in every reference
// the client pulls; under the prefix and a subdomain the image alone.
func (q Request) addressed() string {
	if key, ok := strings.CutPrefix(q.base, "/v2/"); ok {
		return key + "/" + q.Name
	}
	return q.Name
}
