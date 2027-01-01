package dockerhttp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/registry"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/virtual"
	layout "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/generic"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

func virtualPull(kind Kind, method string) bool {
	return (method == http.MethodGet || method == http.MethodHead) && (kind == KindManifest || kind == KindBlob)
}

func unsupportedVirtual(c repo.Config) error {
	return Errorf(http.StatusMethodNotAllowed, CodeUnsupported, "%s is a %s repository, which the registry does not serve yet", c.Key, c.Class)
}

// Virtual permissions come from real members, as the shared item/package walk
// does: a permission target cannot name a virtual repository. The original
// virtual image scope is checked once; member reads must not require new tokens.
func virtualReadable(ctx context.Context, rs virtual.Repos, c repo.Config, name string, d accessapi.Decider) (bool, error) {
	return virtualAllows(ctx, rs, c, func(m repo.Config) bool { return readsImage(d, m, name) })
}

// virtualAllows reports whether allows accepts the virtual repository c or
// one of its members.
func virtualAllows(ctx context.Context, rs virtual.Repos, c repo.Config, allows func(repo.Config) bool) (bool, error) {
	if allows(c) {
		return true, nil
	}
	members, err := virtual.Members(ctx, rs, c, virtual.Options{Order: virtual.Stored})
	if err != nil {
		return false, fmt.Errorf("registry virtual permission members: %w", err)
	} //nolint:wrapcheck // member resolution identifies the lookup
	return slices.ContainsFunc(members, func(m virtual.Member) bool { return allows(m.Repo) }), nil
}

// requireVirtual is Require for a read of the whole image through the
// virtual repository q names.
func (g *Registry) requireVirtual(r *http.Request, q Request) error {
	return g.requireVirtualRead(r, q, func(d accessapi.Decider, c repo.Config) bool { return readsImage(d, c, q.Name) })
}

// requireVirtualRead is requireVirtual with the permissions' answer for the
// virtual repository and each member given by allows.
func (g *Registry) requireVirtualRead(r *http.Request, q Request, allows func(accessapi.Decider, repo.Config) bool) error {
	d, _ := accessapi.DeciderFrom(r.Context())
	if d == nil {
		return q.Require(r, q.Name+"/", accessapi.ActionRead)
	}
	allowed, err := virtualAllows(r.Context(), g.store.Repos(), q.Repo, func(c repo.Config) bool { return allows(d, c) })
	if err != nil {
		return err
	}
	if !allowed {
		return q.refuseVirtual(r)
	}
	p, _ := kernel.FromContext(r.Context())
	if p.Registry != nil && !q.granted(p.Registry, r.Method, accessapi.ActionRead) {
		return Errorf(http.StatusUnauthorized, CodeUnauthorized, "the token does not grant this access to %s", q.scopeName())
	}
	return nil
}

// refuseVirtual is refuse for a read through the virtual repository q names.
// 7.x hides a download refused through a virtual whose own
// hideUnauthorizedResources is on, with the global setting off too
// (DownloadServiceImpl.shouldHideUnauthorisedResponse, 7.161.26).
func (q Request) refuseVirtual(r *http.Request) error {
	p, _ := kernel.FromContext(r.Context())
	refusal := q.refuse(r.Method, p)
	var hideable *apierror.Hideable
	if q.Repo.HideUnauthorizedResources != nil && *q.Repo.HideUnauthorizedResources &&
		errors.As(refusal, &hideable) {
		return hideable.Hidden
	}
	return refusal
}

// writeVirtualRefusal answers err, why a pull through a virtual repository is
// not served. A write-only pusher must be able to probe before uploading
// (Docker 29/containerd), so its HEAD is told the content is unknown, which
// it also is for content it may not read.
func (g *Registry) writeVirtualRefusal(w http.ResponseWriter, r *http.Request, q Request, err error) {
	var denied *apierror.Error
	if errors.As(err, &denied) && (denied.Status == http.StatusUnauthorized || denied.Status == http.StatusForbidden) &&
		r.Method == http.MethodHead && g.virtualPushProbe(r, q) {
		Write(w, q.unknown())
		return
	}
	g.writeErr(w, r, err)
}

// virtualAbsent is absent for a pull through the virtual repository q names.
func (g *Registry) virtualAbsent(r *http.Request, q Request) error {
	if q.Kind == KindManifest && !strings.Contains(q.Reference, ":") {
		return q.unknown()
	}
	d, _ := accessapi.DeciderFrom(r.Context())
	whole, err := virtualReadable(r.Context(), g.store.Repos(), q.Repo, q.Name, d)
	if err != nil {
		return err
	}
	if whole {
		return q.unknown()
	}
	return q.refuseVirtual(r)
}

// virtualPullMembers resolves the members a pull through the virtual
// repository q names asks, with the patterns of the virtual repositories on
// the way applied. A tag names its file, so the patterns judge the path once.
// A digest does not: they judge the copy each local member finds (admits),
// and for a remote member the path its cache keeps the digest at. refused is
// their refusal of that path, the answer when no member serves the digest.
func (g *Registry) virtualPullMembers(ctx context.Context, q *Request) (members []virtual.Member, revision string, refused, err error) {
	path, v := q.storagePath(), q.Repo
	refused = generic.CheckDownload(v, path, false)
	if _, digest := layout.SHA256Hex(q.Reference); !digest {
		if refused != nil {
			return nil, "", refused, nil //nolint:wrapcheck // the refusal is the answer
		}
		members, revision, err = layout.VirtualMembers(ctx, g.store.Repos(), v, path)
		return members, revision, nil, err //nolint:wrapcheck // the layout names itself
	}
	if blacked := generic.CheckBlackedOut(v, path); blacked != nil {
		return nil, "", blacked, nil //nolint:wrapcheck // the refusal is the answer
	}
	if members, revision, err = layout.VirtualMembers(ctx, g.store.Repos(), v, ""); err != nil {
		return nil, "", nil, err //nolint:wrapcheck // the layout names itself
	}
	admitted := func(member, path string) (bool, error) {
		at, _, err := layout.VirtualMembers(ctx, g.store.Repos(), v, path)
		return slices.ContainsFunc(at, func(m virtual.Member) bool { return m.Repo.Key == member }), err //nolint:wrapcheck // the layout names itself
	}
	q.admits = func(member, path string) error {
		if err := generic.CheckDownload(v, path, false); err != nil {
			return err //nolint:wrapcheck // the RejectionError is the answer
		}
		ok, err := admitted(member, path)
		if err == nil && !ok {
			err = fmt.Errorf("registry: %s through %s: %w", path, v.Key, kernel.ErrNotFound)
		}
		return err
	}
	kept := members[:0]
	for _, m := range members {
		ok := m.Repo.Class != repo.Remote
		if !ok && refused == nil {
			if ok, err = admitted(m.Repo.Key, path); err != nil {
				return nil, "", nil, err
			}
		}
		if ok {
			kept = append(kept, m)
		}
	}
	return kept, revision, refused, nil
}

type virtualRead struct {
	q      Request
	member virtual.Member
	item   model.Item
	result source.Result
	remote bool
}

//nolint:contextcheck // the download gates return r with values added to r.Context(), so its context is inherited
func (g *Registry) serveVirtual(w http.ResponseWriter, r *http.Request, q Request) {
	if err := g.requireVirtualRead(r, q, q.mayPull); err != nil {
		g.writeVirtualRefusal(w, r, q, err)
		return
	}
	members, revision, refused, err := g.virtualPullMembers(r.Context(), &q)
	if err != nil {
		g.writeErr(w, r, err)
		return
	}
	if len(members) == 0 && refuse(w, refused) {
		return
	}
	if q.Kind == KindManifest && !manifestReference(q.Reference) {
		Write(w, manifestUnknown(q))
		return
	}
	if q.Kind == KindBlob {
		if _, err := blobDigest(q.Reference); err != nil {
			Write(w, err)
			return
		}
	}
	read, err := g.findVirtual(r, q, members, revision)
	if errors.Is(err, kernel.ErrNotFound) && q.Kind == KindBlob && q.Repo.CachingLocalForeignLayersEnabled != nil && *q.Repo.CachingLocalForeignLayersEnabled {
		read, err = g.virtualForeign(r, q, members)
	}
	if err != nil {
		if errors.Is(err, kernel.ErrNotFound) {
			if !refuse(w, refused) {
				g.writeVirtualRefusal(w, r, q, g.virtualAbsent(r, q))
			}
			return
		}
		if read.remote {
			g.remoteError(w, r, read.q, err)
		} else {
			g.writeErr(w, r, err)
		}
		return
	}
	if g.gate != nil {
		// A member serves the pull; BEFORE_DOWNLOAD reports the virtual
		// repository as originalRepoPath.
		r = itemkit.WithDownloadOrigin(r, q.Repo.Key, q.storagePath())
	}
	if read.remote {
		g.serveRemoteResult(w, r, read.q, read.result)
		return
	}
	if q.Kind == KindManifest {
		g.serveManifest(w, r, read.q, read.item)
		return
	}
	r, ok := g.gateDownload(w, r, read.q.Repo, read.item.FullPath())
	if !ok {
		return
	}
	w.Header().Set(contentDigestHeader, q.Reference)
	setFileHeaders(w.Header(), read.q.Repo, read.item.Name)
	g.serveBlob(w, pullRequest(r, true), read.q.Repo, read.item)
}

func (g *Registry) findVirtual(r *http.Request, q Request, members []virtual.Member, revision string) (virtualRead, error) {
	kind := q.Kind.String()
	if _, digest := layout.SHA256Hex(q.Reference); !digest && q.Kind == KindManifest && q.Repo.ResolveDockerTagsByTimestamp != nil && *q.Repo.ResolveDockerTagsByTimestamp {
		read, found, err := g.latestVirtualTag(r, q, members)
		if err != nil {
			return read, err
		}
		if found {
			g.rememberVirtual(q, read, revision)
			return read, nil
		}
		// A remote cache retains its remote resolution step. Its stored
		// timestamp must not outrank any local or federated tag.
		remotes := make([]virtual.Member, 0, len(members))
		for _, member := range members {
			if member.Repo.Class == repo.Remote {
				remotes = append(remotes, member)
			}
		}
		members = remotes
	}
	if _, digest := layout.SHA256Hex(q.Reference); digest {
		if loc, ok := g.locations.Get(q.Repo.Key, kind, q.Reference, revision); ok {
			for _, m := range members {
				if m.Repo.Key != loc.Key || m.Upstream != loc.Upstream {
					continue
				}
				read, err := g.virtualMember(r, q, m)
				if err == nil {
					return read, nil
				}
				if !virtualPassedOver(err) {
					return read, fmt.Errorf("registry virtual member: %w", err)
				}
				break
			}
			g.locations.Drop(q.Repo.Key, kind, q.Reference)
		}
	}
	for _, m := range members {
		read, err := g.virtualMember(r, q, m)
		if err != nil {
			var upstream *source.HTTPError
			timestampFailure := q.Kind == KindManifest && q.Repo.ResolveDockerTagsByTimestamp != nil && *q.Repo.ResolveDockerTagsByTimestamp && !layout.ValidDigest(q.Reference) &&
				read.remote && errors.As(err, &upstream) && upstream.Status >= http.StatusBadRequest &&
				!errors.As(err, new(*source.HardFailure))
			if virtualPassedOver(err) || timestampFailure {
				continue
			}
			return read, fmt.Errorf("registry virtual member: %w", err)
		}
		g.rememberVirtual(q, read, revision)
		return read, nil
	}
	return virtualRead{}, kernel.ErrNotFound
}

func (g *Registry) latestVirtualTag(r *http.Request, q Request, members []virtual.Member) (virtualRead, bool, error) {
	candidates := []layout.VirtualTagCandidate{}
	reads := map[string]virtualRead{}
	for _, member := range members {
		if member.Repo.Class != repo.Local && member.Repo.Class != repo.Federated {
			continue
		}
		read, err := g.virtualMember(r, q, member)
		if virtualPassedOver(err) {
			continue
		}
		if err != nil {
			return read, false, fmt.Errorf("registry timestamp member: %w", err)
		}
		candidates = append(candidates, layout.VirtualTagCandidate{Member: member, Item: read.item})
		reads[member.Repo.Key] = read
	}
	chosen, found := layout.LatestVirtualTag(candidates)
	return reads[chosen.Member.Repo.Key], found, nil
}

func (g *Registry) rememberVirtual(q Request, read virtualRead, revision string) {
	sum := read.item.Actual.SHA256
	if read.remote {
		if read.result.Item != nil {
			sum = read.result.Item.Actual.SHA256
		} else {
			sum = read.result.Stream.Checksums.SHA256
		}
	}
	g.locations.Put(q.Repo.Key, q.Kind.String(), "sha256:"+sum, revision, layout.MemberLocation{Key: read.member.Repo.Key, Upstream: read.member.Upstream})
}

func (g *Registry) virtualMember(r *http.Request, q Request, m virtual.Member) (virtualRead, error) {
	cacheOnly := !m.Upstream
	mustBeFresh := cacheOnly && (m.Repo.Offline == nil || !*m.Repo.Offline) && !remote.NoOriginUpstream(r.Context(), q.Repo)
	q.Repo = m.Repo
	read := virtualRead{q: q, member: m, remote: m.Repo.Class == repo.Remote}
	d, _ := accessapi.DeciderFrom(r.Context())
	holder := ""
	if q.wholeImage {
		if !readsImage(d, m.Repo, q.Name) {
			return read, kernel.ErrNotFound
		}
	} else if !q.mayPull(d, m.Repo) {
		return read, kernel.ErrNotFound
	}
	if err := generic.CheckBlackedOut(m.Repo, q.storagePath()); err != nil {
		return read, fmt.Errorf("registry virtual member: %w", err)
	}
	if read.remote {
		if g.sources == nil {
			return read, kernel.ErrNotFound
		}
		if !q.wholeImage {
			var ok bool
			var err error
			if holder, ok, err = g.remoteHolder(r.Context(), q, d); err != nil {
				return read, err
			}
			if !ok {
				return read, kernel.ErrNotFound
			}
		}
		result, err := g.readRegistry(r, q, holder, !m.Upstream)
		if err != nil {
			return read, fmt.Errorf("registry virtual member: %w", err)
		}
		if mustBeFresh {
			fresh, err := g.virtualCacheFresh(r.Context(), q, result)
			if err != nil || !fresh {
				if result.Stream != nil {
					_ = result.Stream.Body.Close()
				}
				if err != nil {
					return read, err
				}
				return read, kernel.ErrNotFound
			}
		}
		if result.Revalidate != nil {
			if err = result.Revalidate(r.Context()); err != nil {
				if result.Stream != nil {
					_ = result.Stream.Body.Close()
				}
				return read, fmt.Errorf("registry virtual member: %w", err)
			}
		}
		read.result = result
		return read, nil
	}
	var err error
	if q.Kind == KindManifest {
		read.item, err = g.findManifest(r, q)
		if err == nil {
			err = generic.CheckDownload(m.Repo, read.item.FullPath(), false)
		}
	} else {
		hex, _ := layout.SHA256Hex(q.Reference)
		read.item, err = g.findBlob(r.Context(), q, hex)
	}
	if err != nil {
		return read, fmt.Errorf("registry virtual member: %w", err)
	}
	return read, nil
}

func (s DockerAPI) virtualParents(ctx context.Context, c repo.Config, name, tag string) ([]registry.Parent, error) {
	if s.Registry == nil {
		return nil, apierror.New(http.StatusNotImplemented, "virtual registry reads are not configured")
	}
	g := s.Registry
	r := (&http.Request{Method: http.MethodGet}).WithContext(ctx)
	q := Request{Kind: KindManifest, Repo: c, Name: name, Reference: tag, authenticated: g.authenticated, wholeImage: true}
	if err := generic.CheckDownload(c, q.storagePath(), false); err != nil {
		return nil, fmt.Errorf("registry virtual parents: %w", err)
	}
	members, revision, err := layout.VirtualMembers(ctx, g.store.Repos(), c, q.storagePath())
	if err != nil {
		return nil, fmt.Errorf("registry virtual parents: %w", err)
	}
	read, err := g.findVirtual(r, q, members, revision)
	if err != nil {
		return nil, fmt.Errorf("registry virtual parents: %w", err)
	}
	child := read.item
	if read.remote {
		if read.result.Stream != nil {
			defer read.result.Stream.Body.Close()
		}
		if read.result.Item != nil {
			child = *read.result.Item
		} else {
			child = model.Item{Actual: read.result.Stream.Checksums, Cached: true}
		}
	}
	return g.uploads.ParentsOfManifest(ctx, registry.Owner{Repo: read.q.Repo, Name: name}, child) //nolint:wrapcheck // registry service names its own failures
}

func manifestReference(ref string) bool {
	if strings.Contains(ref, ":") {
		_, ok := layout.SHA256Hex(ref)
		return ok
	}
	return layout.ValidTag(ref) && !layout.ReservedTag(ref)
}

// An upstream's credentials are the remote's, not the caller's. Its refusal
// cannot prevent a later member from serving a virtual pull
// (pkgroute.PassedOver).
func virtualPassedOver(err error) bool { return pkgroute.PassedOver(err) }

// Cache-only source reads intentionally allow stale copies. An online virtual
// cache step must pass expired content to the remote's upstream step instead.
func (g *Registry) virtualCacheFresh(ctx context.Context, q Request, result source.Result) (bool, error) {
	operation := "manifests"
	if q.Kind == KindBlob {
		operation = "blobs"
	}
	resource, err := layout.RegistryResource(q.Name, operation, q.Reference)
	if err != nil {
		return false, fmt.Errorf("registry cache resource: %w", err)
	}
	sha := ""
	if result.Item != nil {
		sha = result.Item.Actual.SHA256
	} else if result.Stream != nil {
		sha = result.Stream.Checksums.SHA256
	}
	now := time.Now().UTC()
	page := kernel.Page{Limit: 128}
	for {
		entries, next, err := g.store.RemoteCache().Exact(ctx, q.Repo.Key, resource.Path, page)
		if err != nil {
			return false, fmt.Errorf("registry cache entries: %w", err)
		}
		for _, entry := range entries {
			if entry.Token.Source != result.Identity || entry.Blob.Checksums.SHA256 != sha {
				continue
			}
			if result.Item != nil && entry.ItemID != result.Item.ID {
				continue
			}
			if remote.Fresh(q.Repo, entry, now) {
				return true, nil
			}
		}
		if next == "" {
			return false, nil
		}
		page.After = next
	}
}
