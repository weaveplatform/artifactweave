package pkgroute

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/virtual"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/middleware"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// Store is what the kit resolves repositories and reads items in, and what
// protocol handlers read and write through Kit.DB(): the artifacts module's
// stores and transactions (port.Store), with the settings and configuration
// documents, the work queue and the lease table, so a handler can hand DB()
// on to the item service's, a format's and the package index's code
// (item.Store, format.Store and pkgindex.Store). It names no access store:
// protocols reach the access module through access/api. Hosted responses also
// require durable admission, including through interface-embedding wrappers.
// Each composite store in app is a Store.
type Store interface {
	item.Store
	port.Store
	CleanupExclusions() artifactsapi.CleanupExclusions
	Settings() settings.SettingsStore
	Configs() configdoc.ConfigStore
	WorkQueue() work.WorkQueue
	Leases() work.LeaseStore
}

// Options is what the server gives every protocol: the store, and the item
// routes' download, deploy and error mapping, so a protocol's files behave
// as the item routes' do.
type Options struct {
	// Store resolves repositories. Nil answers every request 501, as the
	// server's own handlers do without a store.
	Store Store
	// Items returns the item service a deploy goes through, with the
	// server's formats and work queue.
	Items func() *item.Service
	// CurrentAccess refreshes the caller under the shared project guard. It
	// joins the caller's metadata transaction; runtime composition supplies
	// it before any protocol-owned source/item/work locks. Standalone kits
	// without an access module leave it nil.
	CurrentAccess func(context.Context) (kernel.Principal, accessapi.Decider, error)
	// ServeItem answers GET or HEAD of a file in c with the item routes'
	// download, which applies the download redirect policy (decision 0029),
	// sets the checksum headers and counts the download.
	ServeItem func(w http.ResponseWriter, r *http.Request, c repo.Config, it model.Item)
	// NameStream names the remote file at path in c that ServeResult serves
	// from its stream rather than from a kept copy, in the form ServeItem
	// names the copy (ServeNamedStream). Nil names none.
	NameStream func(c repo.Config, path string) FileNames
	// GateDownload runs the download gates (HOOK-01) for the remote file at
	// path in c before ServeResult serves it from its stream, and returns
	// the request to serve with; an error is the refusal, which Error
	// answers in the protocol's envelope. Nil serves every stream. A file
	// served through ServeItem is gated there.
	GateDownload func(w http.ResponseWriter, r *http.Request, c repo.Config, path string) (*http.Request, error)
	// DeployItem delegates a PUT with its escaped repository-relative path,
	// including matrix parameters and any trailing slash.
	DeployItem func(http.ResponseWriter, *http.Request, repo.Config, string)
	// ItemError turns an item service error into the *apierror.Error the
	// item routes answer with, so a format's RejectionError keeps its status.
	ItemError func(ctx context.Context, op string, err error) error
	// Created answers 201 to a deploy that stored it, with the item routes'
	// deploy body. Nil answers 201 with no body.
	Created func(w http.ResponseWriter, r *http.Request, it model.Item)
	// Fault records an unexpected error for the embedding caller; nil adds
	// no callback to the shared request cause recording.
	Fault func(*http.Request, error)
	// NoUpstream reports whether a package handler's walk through the
	// virtual repository v leaves out its remote members' upstreams and
	// reads their caches alone, as 7.x does for a request from another
	// Artifactory while v's artifactoryRequestsCanRetrieveRemoteArtifacts
	// is off (decision 0008, R7;
	// https://github.com/weaveplatform/artifactweave/issues/1542). Nil
	// takes every upstream step.
	NoUpstream func(r *http.Request, v repo.Config) bool
	// Logger receives the warning for a virtual repository's member that
	// a walk passed over for a fault (WarnPassedOver); nil means
	// slog.Default.
	Logger *slog.Logger
	// Cache is the server's merged virtual metadata cache, which Merged and
	// MergedPart keep documents in for virtualRetrievalCachePeriodSecs
	// (decision 0008, R8). Nil merges on every request.
	Cache *virtual.Cache
}

// Protocol is one format's protocol.
type Protocol struct {
	// MergeWait bounds waiting on another merge; an expired waiter builds its
	// own answer. Zero keeps the existing unbounded wait.
	MergeWait time.Duration
	// Name is the segment after /artifactory/api/, such as "npm" or "go".
	Name string
	// Types are the package types whose repositories the protocol serves.
	// A repository of another type answers 404, as a missing one does.
	Types []repo.PackageType
	// ErrorProfile selects the error envelope, content type, and default
	// authentication challenge expected by the protocol's clients.
	ErrorProfile apierror.Profile
	// Reserved are the JFrog operations beside the protocol, as paths after
	// the prefix whose {...} segments match any one segment: "auth",
	// "{repoKey}/reindex". chi routes an operation's own methods to the
	// generated servers ahead of the kit, so a request for one that reaches
	// the kit used a method no route serves, and answers 405, in the
	// Artifactory envelope, rather than being read as a package path.
	Reserved []string
	// DirectPaths are paths below a repository key, as prefixes of the
	// escaped path after it, that reach the protocol's routes in a MemberOnly
	// repository too: Go's "sumdb/" (decision 0035), which a remote serves
	// though its modules are read through a virtual repository. On them a
	// repository of another package type, or of a class the protocol has no
	// Source for, answers as a missing one does (NoRepository), since the
	// go command moves on from a 404 alone and a caller learns nothing from
	// it. The route answers for every other repository it does not serve.
	DirectPaths []string
	// Resolve finds the repository key in rel, the escaped path after
	// /artifactory/api/<name>/, for a protocol whose key is not always the
	// path's first segment: Terraform encodes it into a namespace,
	// "v1/modules/<repo>__<ns>/..." (decision 0040). It returns the
	// candidates in the order they are tried, and the first that names a
	// repository wins, without regard to case: keys are unique that way
	// (research 03), and Terraform sends provider namespaces in lower case,
	// so a key with capitals is reachable only so. No candidate answers 404.
	// FirstSegment and SplitKey build candidates. Nil takes the first
	// segment and matches it exactly, as npm and Go do.
	Resolve func(rel string) []Key
	// Challenge reports whether an anonymous request to repository c
	// answers 401, with the Basic challenge, before it is routed, whatever
	// the anonymous user may read: NuGet's forceNugetAuthentication
	// (decision 0038). The NuGet client sends its credentials only after a
	// 401, so a route that answered an anonymous caller with what it may
	// read would never receive them. Nil challenges no repository.
	Challenge func(c repo.Config) bool
	// Host are the protocol's routes outside /artifactory/api/<name>/, at
	// the host root, such as Terraform's discovery document (decision
	// 0040). Mount registers them before the generated servers.
	Host []HostRoute
	// Signed reports a request under the protocol's prefix that carries its
	// own authorization in its URL: Terraform's time-limited download URLs,
	// which Terraform fetches without credentials (decision 0040). The
	// server serves it without authenticating it, whatever credentials it
	// carries, and its handler checks the signature. Its repository key is
	// its first segment whatever Resolve would find, since a signed URL
	// names the repository first. Nil signs nothing.
	Signed func(r *http.Request) bool
	// Sources serves each repository class the protocol reads, the seam
	// remote (P9, decision 0007) and virtual (P10, decision 0008) classes
	// plug into. Nil serves local and federated repositories from their own
	// items. Any other class answers 501 naming it (decision 0032). A
	// protocol serves a virtual repository's files through its members by
	// registering Virtual for repo.Virtual.
	Sources map[repo.Class]Source
	// MemberOnly leaves these sources available to a virtual member walk
	// while preserving the unsupported-class answer on direct requests,
	// DirectPaths aside. Go remotes are reachable only through a virtual
	// repository in 7.x.
	MemberOnly []repo.Class
	// NoPriority leaves the members' priorityResolution out of the order a
	// virtual repository's members are walked in (virtual.Options), for a
	// package type whose 7.x virtual repository ignores it.
	NoPriority bool
	// Routes registers the protocol's handlers on the router for one
	// repository, with paths relative to /artifactory/api/<name>/{repoKey},
	// or to the Rest of the Key that Resolve found. chi matches them
	// against the escaped path, so a parameter keeps its escapes; ParsePath
	// decodes them. What the router answers no route for is 404 or 405 in
	// the protocol's envelope.
	Routes func(r chi.Router, k *Kit)
}

// Key is a candidate for the repository key in a protocol's path, which
// Protocol.Resolve returns.
type Key struct {
	// Key is the repository key as the path carries it, escaped. The kit
	// decodes it; a malformed escape answers 400.
	Key string
	// CacheOnly is set by native protocols that accept a remote -cache alias.
	CacheOnly bool
	// Rest is the escaped path the protocol's routes match once Key names a
	// repository, without its leading slash; Request.Rest carries it.
	Rest string
}

// FirstSegment is the candidate the kit takes when a protocol has no
// Resolve: the first segment of rel is the key and what follows it the
// rest. An empty first segment names no repository. A protocol's Resolve
// falls back on it for the paths that name the key first, as Terraform's
// repository-scoped forms do.
func FirstSegment(rel string) []Key {
	key, rest, _ := strings.Cut(rel, "/")
	if key == "" {
		return nil
	}
	return []Key{{Key: key, Rest: rest}}
}

// SplitKey splits seg, a path segment that starts with a repository key
// joined to the rest by sep, at each sep in turn from the left, and returns
// each split as a Key whose Rest is what follows that sep. A split with an
// empty side is left out. Terraform joins a module's key and namespace with
// "__" and a provider's with "-rt-ns-" (decision 0040), and both may occur
// in a key, so every split is a candidate and the store decides.
func SplitKey(seg, sep string) []Key {
	var out []Key
	for i := 0; sep != ""; i++ {
		at := strings.Index(seg[i:], sep)
		if at < 0 {
			break
		}
		i += at
		if key, rest := seg[:i], seg[i+len(sep):]; key != "" && rest != "" {
			out = append(out, Key{Key: key, Rest: rest})
		}
	}
	return out
}

// HostRoute is a protocol's route at a path from the host root.
type HostRoute struct {
	// Path is the route's escaped path from the host root, such as
	// "/.well-known/terraform.json".
	Path string
	// Methods are the methods it serves. Any other answers 405 in the
	// protocol's envelope.
	Methods []string
	// Unauthenticated routes are served before authentication, whatever
	// credentials the request carries, which are then not read: 7.x serves
	// Terraform's discovery document to anyone, and Terraform sends any
	// token it holds with it, so an expired token must not end in "failed
	// to request discovery document" (decision 0040). The server asks
	// SkipsAuthentication before it authenticates.
	Unauthenticated bool
	// Serve answers the route.
	Serve func(w http.ResponseWriter, r *http.Request, k *Kit)
}

// direct reports whether rest, the escaped path after a repository key, is
// one of p's DirectPaths.
func (p Protocol) direct(rest string) bool {
	return slices.ContainsFunc(p.DirectPaths, func(prefix string) bool {
		return strings.HasPrefix(rest, prefix)
	})
}

// NoRepository is the 404 for a repository key that names no repository, for
// a route that must not tell a repository it does not serve, or the caller
// may not read, from a missing one.
func NoRepository(key string) error {
	return apierror.New(http.StatusNotFound, fmt.Sprintf("Repository '%s' does not exist", key))
}

// SkipsAuthentication reports whether r reaches p's routes without being
// authenticated: one of its Unauthenticated host routes, or a Signed
// request.
func (p Protocol) SkipsAuthentication(r *http.Request) bool {
	escaped := r.URL.EscapedPath()
	return slices.ContainsFunc(p.Host, func(h HostRoute) bool {
		return h.Unauthenticated && h.Path == escaped
	}) || p.signed(r)
}

// signed reports a Signed request under p's prefix. The prefix is checked
// here so that no query parameter skips authentication on another route.
func (p Protocol) signed(r *http.Request) bool {
	return p.Signed != nil &&
		strings.HasPrefix(r.URL.EscapedPath(), "/artifactory/api/"+p.Name+"/") &&
		p.Signed(r)
}

// Source reads a repository's items for a protocol.
type Source interface {
	// Item returns the file or folder at path as c's class finds it, with
	// the repository it lives in, or an error wrapping kernel.ErrNotFound.
	Item(ctx context.Context, st Store, c repo.Config, path string) (Found, error)
}

// Found is an item a Source found, with the repository that holds it: for
// a virtual repository, one of its members.
type Found struct {
	Repo repo.Config
	Item model.Item
}

// Local reads a local or federated repository's own items.
type Local struct{}

// Item returns the item at path in c.
func (Local) Item(ctx context.Context, st Store, c repo.Config, path string) (Found, error) {
	it, err := st.Items().Get(ctx, c.Key, false, path)
	if err != nil {
		return Found{}, fmt.Errorf("item %s/%s: %w", c.Key, path, err)
	}
	return Found{Repo: c, Item: it}, nil
}

// Virtual is a virtual repository's Source for single-file reads: the
// first real member, in the package handlers' walk (virtual.Package, with
// MergeMembers' pass-overs), whose own Source finds the path. A member
// that is of another type, of a class the protocol has no Source for,
// blacked out or whose patterns reject the path, or that the caller may not
// read at it, is passed over silently, and so is a read PassedOver
// reports; nothing found is kernel.ErrNotFound, which the kit answers
// "Could not find resource". A remote member's Remote has no single-item
// lookup, since its reads stream (Read), so the walk passes it over; a
// protocol reads a remote member's file through its member request.
//
// The virtual repository is never asked for Read itself: no permission
// target can name one (decision 0006), and 7.x decides a read through it by
// each member's (decision 0008, R3). Mount binds the zero value a protocol
// registers to its kit, whose Sources it reads the members through; an
// unbound one supports no lookup.
type Virtual struct{ k *Kit }

// Item returns the file or folder at path in the first member of the
// virtual repository c that holds it and that the caller may read.
func (v Virtual) Item(ctx context.Context, st Store, c repo.Config, path string) (Found, error) {
	if v.k == nil {
		return Found{}, source.ErrUnsupported
	}
	steps, err := virtual.Members(ctx, st.Repos(), c, virtual.Options{
		Order: virtual.Package, Path: path, NoPriority: v.k.p.NoPriority,
	})
	if err != nil {
		return Found{}, fmt.Errorf("%s: %w", v.k.p.Name, err)
	}
	for _, m := range steps {
		src, ok := v.k.walkSource(ctx, c, m.Repo, path, path, true)
		if !ok {
			continue
		}
		f, err := src.Item(ctx, st, m.Repo, path)
		switch {
		case errors.Is(err, source.ErrUnsupported), PassedOver(err):
			continue
		case err != nil:
			return Found{}, fmt.Errorf("%s: member %s: %w", v.k.p.Name, m.Repo.Key, err)
		case !readable(ctx, f.Repo, f.Item.FullPath(), f.Item.Folder):
			// The folder check above admits a caller who may read only
			// below path; a file needs Read on itself.
			continue
		}
		return f, nil
	}
	return Found{}, fmt.Errorf("%s: %s:%s: %w", v.k.p.Name, c.Key, path, kernel.ErrNotFound)
}

// Kit is one protocol mounted on a router. Its handlers call its helpers,
// which answer in the protocol's envelope.
type Kit struct {
	o        Options
	p        Protocol
	prefix   string
	reserved [][]string
}

// Mount claims prefix /artifactory/api/<name>/{repoKey} on r for p, or
// /artifactory/api/<name>/ when p has a Resolve, and p's host routes,
// before the generated servers are mounted (decision 0032), and returns the
// kit p's routes were given.
func Mount(r chi.Router, o Options, p Protocol) *Kit {
	k := newKit(o, p)
	for _, path := range p.Reserved {
		k.reserved = append(k.reserved, strings.Split(path, "/"))
	}
	routes := func(sub chi.Router) {
		sub.NotFound(func(w http.ResponseWriter, r *http.Request) {
			k.Error(
				w,
				r,
				apierror.New(http.StatusNotFound, "not found: "+r.Method+" "+safePath(r.URL.Path)),
			)
		})
		sub.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
			k.Error(w, r, methodNotAllowed(r))
		})
		if p.Routes != nil {
			p.Routes(sub, k)
		}
	}
	if p.Resolve == nil {
		r.Route(k.prefix+"/{repoKey}", func(sub chi.Router) {
			sub.Use(k.resolve)
			routes(sub)
		})
	} else {
		// The key may be anywhere in the path, so the kit takes the whole
		// prefix and routes the Rest it resolved. chi still prefers the
		// generated operations' patterns, such as {repoKey}/reindex, to
		// this catch-all.
		sub := chi.NewRouter()
		routes(sub)
		r.Handle(k.prefix+"/*", k.resolve(sub))
	}
	for _, h := range p.Host {
		r.HandleFunc(h.Path, func(w http.ResponseWriter, r *http.Request) {
			if !slices.Contains(h.Methods, r.Method) {
				k.Error(w, r, methodNotAllowed(r))
				return
			}
			h.Serve(w, r, k)
		})
	}
	return k
}

// newKit is the kit of p over o, its Sources defaulted and its Virtual
// source bound to it, before any route is claimed.
func newKit(o Options, p Protocol) *Kit {
	k := &Kit{o: o, p: p, prefix: "/artifactory/api/" + p.Name}
	if k.p.Sources == nil {
		k.p.Sources = map[repo.Class]Source{repo.Local: Local{}, repo.Federated: Local{}}
	}
	if _, ok := k.p.Sources[repo.Virtual].(Virtual); ok {
		// A copy, so binding never reaches into a map the protocol mounts
		// elsewhere too.
		k.p.Sources = maps.Clone(k.p.Sources)
		k.p.Sources[repo.Virtual] = Virtual{k: k}
	}
	return k
}

func methodNotAllowed(r *http.Request) error {
	return apierror.New(
		http.StatusMethodNotAllowed,
		"method not allowed: "+r.Method+" "+safePath(r.URL.Path),
	)
}

// safePath removes the key that LuaRocks' upload client puts in its URL.
// The key can be an identity token, and error responses must not echo it.
func safePath(path string) string {
	rest, ok := strings.CutPrefix(path, "/artifactory/api/luarocks/")
	if !ok {
		return path
	}
	parts := strings.Split(rest, "/")
	if len(parts) < 5 || parts[1] != "api" || parts[2] != "1" {
		return path
	}
	parts[3] = "[redacted]"
	return "/artifactory/api/luarocks/" + strings.Join(parts, "/")
}

// Request is a protocol request whose repository is resolved and served.
type Request struct {
	// Repo is the repository the request addressed.
	Repo repo.Config
	// CacheOnly identifies a remote -cache URL selected by the native adapter.
	CacheOnly bool
	// Source reads Repo's items.
	Source Source
	// Rest is the escaped path after the repository key, without its
	// leading slash; ParsePath parses it.
	Rest string
	// virtual is the virtual repository a member request came through
	// (MemberRequest), whose own patterns a download checks before the
	// member's policy.
	virtual *repo.Config
}

type requestKey struct{}

// RequestFrom returns the request Mount resolved; a handler registered
// through Routes always has one.
func RequestFrom(r *http.Request) Request {
	q, _ := r.Context().Value(requestKey{}).(Request)
	// A project-scoped remote's format code reads the shared repository's
	// routes as if they were its configured upstream (#487).
	q.Repo = remote.SourceConfig(q.Repo)
	return q
}

// CacheRequest is r reading a remote repository's cache alone, as a -cache
// URL does, for a protocol that can answer without the file on a miss.
func CacheRequest(r *http.Request) *http.Request {
	q := RequestFrom(r)
	q.CacheOnly = true
	return r.WithContext(context.WithValue(r.Context(), requestKey{}, q))
}

// MemberRequest keeps the authenticated caller and route while resolving a
// virtual repository request against one concrete member. Protocol handlers
// still check both the virtual path and the member path before disclosure.
// The class and type gate is repeated here because virtual membership can
// change after the virtual repository was configured. It answers 400 for a
// virtual member, one of another type and one of a class the protocol has
// no Source for, for a protocol that walks a virtual repository's own
// list; MergeMembers' walk flattens nested virtual repositories and passes
// over the others instead.
func (k *Kit) MemberRequest(r *http.Request, member repo.Config) (*http.Request, error) {
	q := RequestFrom(r)
	if q.Repo.Class != repo.Virtual || member.Class == repo.Virtual ||
		!repo.AcceptsMember(q.Repo.PackageType, member.PackageType) {
		return nil, apierror.New(http.StatusBadRequest, "invalid virtual repository member")
	}
	src, ok := k.p.Sources[member.Class]
	if !ok {
		return nil, apierror.New(http.StatusBadRequest, "unsupported virtual repository member")
	}
	return memberRequest(r, q.Repo, virtual.Member{Repo: member, Upstream: true}, src), nil
}

// memberRequest is r resolved against m, a real member of the virtual
// repository v that src reads. A remote member's step without its upstream
// reads the cache alone (Request.CacheOnly), as the walk asks of it
// (virtual.Options.NoUpstream).
func memberRequest(r *http.Request, v repo.Config, m virtual.Member, src Source) *http.Request {
	q := RequestFrom(r)
	q.Repo, q.Source, q.virtual = m.Repo, src, &v
	q.CacheOnly = m.Repo.Class == repo.Remote && !m.Upstream
	return r.WithContext(context.WithValue(r.Context(), requestKey{}, q))
}

// resolve answers a reserved operation's other methods, resolves the
// repository, checks its type, challenges an anonymous caller where the
// protocol says so, passes the class gate, and hands the request on with
// its Request.
func (k *Kit) resolve(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rel := strings.TrimPrefix(r.URL.EscapedPath(), k.prefix+"/")
		if k.isReserved(rel) {
			// The operation's own answers are Artifactory's, so its 405 is
			// in that envelope too, not the protocol's (RTFACT-30181).
			apierror.Write(w, apierror.ProfileArtifactory, methodNotAllowed(r))
			return
		}
		keys := FirstSegment(rel)
		if k.p.Resolve != nil && !k.p.signed(r) {
			keys = k.p.Resolve(rel)
		}
		if len(keys) == 0 {
			k.Error(
				w,
				r,
				apierror.New(http.StatusNotFound, "not found: "+r.Method+" "+safePath(r.URL.Path)),
			)
			return
		}
		for i, key := range keys {
			decoded, err := url.PathUnescape(key.Key)
			if err != nil {
				k.Error(w, r, badRequestf("malformed repository key %q", key.Key))
				return
			}
			keys[i].Key = decoded
		}
		if k.o.Store == nil {
			k.Error(w, r, apierror.ErrNotImplemented)
			return
		}
		c, key, err := k.lookup(r.Context(), keys)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			k.Error(w, r, NoRepository(keys[0].Key))
			return
		case err != nil:
			k.Error(w, r, err)
			return
		case !slices.Contains(k.p.Types, c.PackageType) && k.p.direct(key.Rest):
			k.Error(w, r, NoRepository(key.Key))
			return
		case !slices.Contains(k.p.Types, c.PackageType):
			// [I] Artifactory's answer for another type is unknown (research
			// 26 section 6, item 6); 404 is what the registry answers.
			k.Error(w, r, apierror.New(http.StatusNotFound,
				fmt.Sprintf("Repository '%s' is not a %s repository", c.Key, k.p.Name)))
			return
		case k.p.Challenge != nil && k.p.Challenge(c) && anonymous(r):
			// Ahead of the class gate, so a client of a remote or virtual
			// repository learns to send credentials now, as it will need
			// to once P9 and P10 serve it.
			k.Error(w, r, kernel.ErrUnauthenticated)
			return
		}
		src, ok := k.p.Sources[c.Class]
		direct := k.p.direct(key.Rest)
		if !ok && direct {
			k.Error(w, r, NoRepository(key.Key))
			return
		}
		if !ok || !direct && slices.Contains(k.p.MemberOnly, c.Class) {
			k.Error(w, r, apierror.New(http.StatusNotImplemented, fmt.Sprintf(
				"'%s' is a %s repository, which artifactweave does not serve through the %s API yet",
				c.Key,
				c.Class,
				k.p.Name,
			)))
			return
		}
		if k.p.Resolve != nil {
			// The routes match the Rest, as chi's Mount would have them
			// match what follows a sub-router's pattern.
			rctx := chi.RouteContext(r.Context())
			rctx.RoutePath = "/" + key.Rest
			if n := len(rctx.URLParams.Keys) - 1; n >= 0 && rctx.URLParams.Keys[n] == "*" &&
				len(rctx.URLParams.Values) > n {
				rctx.URLParams.Values[n] = ""
			}
		}
		if key.CacheOnly && c.Class != repo.Remote {
			k.Error(w, r, apierror.New(http.StatusNotFound, "not a remote cache repository"))
			return
		}
		q := Request{Repo: c, Source: src, Rest: key.Rest, CacheOnly: key.CacheOnly}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestKey{}, q)))
	})
}

// lookup returns the repository the first of keys names, and that key. A
// Resolve's candidates also match a key in another case, which needs the
// list of repositories: it is read once, and only when an exact key
// misses. Nothing found is an error wrapping kernel.ErrNotFound.
func (k *Kit) lookup(ctx context.Context, keys []Key) (repo.Config, Key, error) {
	repos := k.o.Store.Repos()
	var all []repo.Config
	listed := false
	for _, key := range keys {
		c, err := repos.Get(ctx, key.Key)
		switch {
		case err == nil:
			return c, key, nil
		case !errors.Is(err, kernel.ErrNotFound):
			return repo.Config{}, key, fmt.Errorf("get repository %s: %w", key.Key, err)
		case k.p.Resolve == nil:
			continue
		case !listed:
			if all, err = repos.List(ctx, port.RepoFilter{}); err != nil {
				return repo.Config{}, key, fmt.Errorf("list repositories: %w", err)
			}
			listed = true
		}
		if i := slices.IndexFunc(all, func(c repo.Config) bool {
			return strings.EqualFold(c.Key, key.Key)
		}); i >= 0 {
			return all[i], key, nil
		}
	}
	return repo.Config{}, Key{}, fmt.Errorf("%s: %w", k.p.Name, kernel.ErrNotFound)
}

// anonymous reports whether r carries no credentials: the anonymous
// principal, or none at all.
func anonymous(r *http.Request) bool {
	p, ok := kernel.FromContext(r.Context())
	return !ok || p.Anonymous
}

// isReserved reports whether rel, an escaped path after the prefix, is one
// of the protocol's reserved operations.
func (k *Kit) isReserved(rel string) bool {
	segs := strings.Split(strings.Trim(rel, "/"), "/")
	return slices.ContainsFunc(k.reserved, func(op []string) bool {
		if len(op) != len(segs) {
			return false
		}
		for i, s := range op {
			if !strings.HasPrefix(s, "{") && s != segs[i] {
				return false
			}
		}
		return true
	})
}

// Error answers err in the protocol's envelope. An error that is not an
// *apierror.Error is a fault: it goes to the access log and the client
// gets a bare 500, or a 503 when a busy store made a read fail
// (httpkit.BusyRead). A remote's refused cache fill answers the missing right
// (FillAnswer).
func (k *Kit) Error(w http.ResponseWriter, r *http.Request, err error) {
	err = FillAnswer(r, err)
	var typed *apierror.Error
	if !errors.As(err, &typed) {
		if k.o.Fault != nil {
			k.o.Fault(r, err)
		}
		err = httpkit.MarkBusy(err, err)
	}
	httpkit.WriteErrProfile(w, r, k.p.ErrorProfile, err)
}

// Can reports whether the caller holds every action in want on path in the
// request's repository, for a handler that filters what it lists by what
// the caller may read. A request without a principal holds nothing, and so
// does one whose permissions were never evaluated: the server's middleware
// evaluates them for every request.
func (k *Kit) Can(r *http.Request, path string, want accessapi.Actions) bool {
	return can(r, RequestFrom(r).Repo, path, want)
}

func can(r *http.Request, c repo.Config, path string, want accessapi.Actions) bool {
	d, ok := accessapi.DeciderFrom(r.Context())
	if !ok {
		return false
	}
	return d.Allows(accessapi.ResourceArtifact, port.Target(c), path, want)
}

// readable reports whether the caller of ctx may read path in c, or, for a
// folder, a path at or below it.
func readable(ctx context.Context, c repo.Config, path string, folder bool) bool {
	d, ok := accessapi.DeciderFrom(ctx)
	if !ok {
		return false
	}
	at := port.Target(c)
	if folder {
		return d.AllowsFolder(accessapi.ResourceArtifact, at, path, accessapi.ActionRead)
	}
	return d.Allows(accessapi.ResourceArtifact, at, path, accessapi.ActionRead)
}

// Require is Can, answering the refusal when it fails: 401 to an anonymous
// caller or one without credentials, so it sends them, and 403 to anyone
// else, as the item routes refuse.
func (k *Kit) Require(
	w http.ResponseWriter,
	r *http.Request,
	path string,
	want accessapi.Actions,
) bool {
	if k.Can(r, path, want) {
		return true
	}
	k.Error(w, r, refusal(r))
	return false
}

// RequireFolder is Require for a folder, which a caller may read when it
// may read a path below it. A protocol that answers for a whole package,
// such as npm's packument, asks it of the package's folder before saying
// whether the package exists, so a refusal says nothing about what is
// there.
func (k *Kit) RequireFolder(
	w http.ResponseWriter,
	r *http.Request,
	path string,
	want accessapi.Actions,
) bool {
	if k.CanFolder(r, path, want) {
		return true
	}
	k.Error(w, r, refusal(r))
	return false
}

// RequireRoot is RequireFolder of the repository's root for Read, the gate
// a protocol asks before it builds a document of the whole repository, such
// as an index. A virtual repository is never asked itself: no permission
// target can name one (decision 0006), and its members decide, its root
// readable when any member's is, nested virtual repositories flattened, and
// always to an administrator (AuthorizationServiceBase.
// computeUserHasPermissionsOnRepositoryRoot 1047-1078, 7.161.26), as the
// item routes' gate asks it (itemkit's Access.Admits). A caller who passes
// still gets only what the members it may read hold: the merge's walk
// passes over the others (decision 0008, R3).
func (k *Kit) RequireRoot(w http.ResponseWriter, r *http.Request) bool {
	v := RequestFrom(r).Repo
	if v.Class != repo.Virtual {
		return k.RequireFolder(w, r, "", accessapi.ActionRead)
	}
	d, ok := accessapi.DeciderFrom(r.Context())
	if ok && d.IsAdmin() {
		return true
	}
	members, err := virtual.Members(r.Context(), k.o.Store.Repos(), v,
		virtual.Options{Order: virtual.Stored})
	if err != nil {
		k.Error(w, r, fmt.Errorf("%s: members of %s: %w", k.p.Name, v.Key, err))
		return false
	}
	for _, m := range members {
		if readable(r.Context(), m.Repo, "", true) {
			return true
		}
	}
	k.Error(w, r, refusal(r))
	return false
}

// CanFolder is Can for a folder, which a caller may act on when it may act
// on a path below it, for a handler that accepts more than one right
// before it knows which the request needs.
func (k *Kit) CanFolder(r *http.Request, path string, want accessapi.Actions) bool {
	d, ok := accessapi.DeciderFrom(r.Context())
	if !ok {
		return false
	}
	c := RequestFrom(r).Repo
	return d.AllowsFolder(accessapi.ResourceArtifact, port.Target(c), path, want)
}

// CanAll reports whether the caller holds every action in want on every
// path below folder ("" for the whole repository) in the request's
// repository (accessapi.Decider.AllowsAll). A list that filters what it
// answers by Can asks it first: when it holds, Can holds for every entry,
// so the list may count and page in the store, and its answer is the one
// the filter gives. When it does not, the list filters each entry.
func (k *Kit) CanAll(r *http.Request, folder string, want accessapi.Actions) bool {
	d, ok := accessapi.DeciderFrom(r.Context())
	if !ok {
		return false
	}
	c := RequestFrom(r).Repo
	return d.AllowsAll(accessapi.ResourceArtifact, port.Target(c), folder, want)
}

// Annotate changes the properties of it, a file of the request's
// repository, through the item service, so a format whose index follows
// properties follows this change too: set replaces the values of its keys
// and remove drops keys. The caller needs Annotate on it. Inside a
// transaction of DB's, it joins that transaction.
func (k *Kit) Annotate(
	r *http.Request,
	it model.Item,
	set model.Properties,
	remove []string,
) error {
	return k.Tx(r.Context(), func(ctx context.Context) error {
		r := r.WithContext(ctx)
		c := RequestFrom(r).Repo
		if !can(r, c, it.FullPath(), accessapi.ActionAnnotate) {
			return refusal(r)
		}
		if err := k.o.Items().Annotate(ctx, c, it, set, remove); err != nil {
			return k.o.ItemError(ctx, "annotate", err)
		}
		return nil
	})
}

// Delete removes the file at path in the request's repository through the
// item service, to the trash can while it is on, as the item routes'
// delete does. The caller needs Delete on path. A missing file, or a
// folder, answers 404. Inside a transaction of DB's, it joins that
// transaction.
func (k *Kit) Delete(r *http.Request, path string) error {
	ctx := r.Context()
	c := RequestFrom(r).Repo
	if !can(r, c, path, accessapi.ActionDelete) {
		return refusal(r)
	}
	it, err := k.o.Store.Items().Get(ctx, c.Key, false, path)
	switch {
	case errors.Is(err, kernel.ErrNotFound) || err == nil && it.Folder:
		return apierror.New(http.StatusNotFound, "Could not find resource")
	case err != nil:
		return fmt.Errorf("get item %s/%s: %w", c.Key, path, err)
	}
	p, _ := kernel.FromContext(ctx)
	if _, err := k.o.Items().Delete(ctx, k.writeTarget(c, path), p.Name); err != nil {
		return k.o.ItemError(ctx, "delete", err)
	}
	return nil
}

// DeleteTree removes a protocol revision only after checking Delete on every
// descendant. The item service performs the actual removal in one transaction.
func (k *Kit) DeleteTree(r *http.Request, path string) error {
	// BEFORE_DELETE runs before the transaction (baseline rule 13), and
	// only for a caller who may make the delete, which the transaction
	// checks again under its guard. Without a worker for the repository
	// the tree is listed once, in the transaction.
	if k.o.Items().GatesDelete(r.Context(), RequestFrom(r).Repo.Key) {
		if err := k.treeDeletable(r, path); err != nil {
			return err
		}
		var err error
		if r, err = k.GateDeletes(r, path); err != nil {
			return err
		}
	}
	return k.Tx(r.Context(), func(ctx context.Context) error {
		return k.deleteTree(r.WithContext(ctx), path)
	})
}

// treeDeletable checks that the caller holds Delete on path and on every
// item below it.
func (k *Kit) treeDeletable(r *http.Request, path string) error {
	ctx := r.Context()
	c := RequestFrom(r).Repo
	if c.Class != repo.Local && c.Class != repo.Federated {
		return apierror.New(http.StatusMethodNotAllowed, "repository does not accept deletes")
	}
	if !k.CanFolder(r, path, accessapi.ActionDelete) {
		return refusal(r)
	}
	for page := (kernel.Page{Limit: 1000}); ; {
		items, next, err := k.o.Store.Items().Descendants(ctx, c.Key, false, path, page)
		if err != nil {
			return fmt.Errorf("list revision for delete: %w", err)
		}
		for _, it := range items {
			if !can(r, c, it.FullPath(), accessapi.ActionDelete) {
				return refusal(r)
			}
		}
		if next == "" {
			return nil
		}
		page.After = next
	}
}

func (k *Kit) deleteTree(r *http.Request, path string) error {
	ctx := r.Context()
	c := RequestFrom(r).Repo
	if err := k.treeDeletable(r, path); err != nil {
		return err
	}
	p, _ := kernel.FromContext(ctx)
	// This operation permits a root reached through allowed descendants;
	// it checked every descendant above under the current authority guard.
	// Do not replace that contract with an exact-file grant on the root.
	if _, err := k.o.Items().Delete(ctx, item.Target{Repo: c, Path: path}, p.Name); err != nil {
		return k.o.ItemError(ctx, "delete", err)
	}
	return nil
}

func refusal(r *http.Request) error {
	if p, ok := kernel.FromContext(r.Context()); ok && !p.Anonymous {
		return kernel.ErrForbidden
	}
	return kernel.ErrUnauthenticated
}

// DB is the store the kit resolves repositories in, for a handler that
// reads the package index (decision 0018) or lists a folder: Go's version
// lists and npm's packuments are built from the index.
func (k *Kit) DB() Store { return k.o.Store }

// DownloadItem returns the item at path in the request's repository,
// through its Source, for a lookup whose answer serves it: a file a
// download serves, or a stored metadata document answered from its own
// path. The download policy (Request.download) refuses path first, whether
// the item exists or not. That refusal is kernel.ErrNotFound to the caller,
// which passes over it as it passes over a missing item, and Error answers
// its 404 with the item routes' message. The caller checks read permission
// first.
func (k *Kit) DownloadItem(r *http.Request, path string) (Found, error) {
	q := RequestFrom(r)
	if err := q.download(path); err != nil {
		return Found{}, fmt.Errorf("%s: %w", k.p.Name, err)
	}
	return k.find(r, q, path)
}

// StoredItem returns the item stored at path in the request's repository,
// through its Source, whatever the download policy says of path, for a
// lookup whose answer does not serve it. Listings use it: Artifactory
// lists a release whose file the include and exclude patterns reject and
// refuses only the file's download (RTFACT-24511, RTFACT-29572,
// RTFACT-8218), so a listing that looked its files up with DownloadItem
// would drop the release. So does a lookup behind a write, such as whether
// a deploy replaces a file, which the deploy's own checks refuse.
func (k *Kit) StoredItem(r *http.Request, path string) (Found, error) {
	return k.find(r, RequestFrom(r), path)
}

func (k *Kit) find(r *http.Request, q Request, path string) (Found, error) {
	f, err := q.Source.Item(r.Context(), k.o.Store, q.Repo, path)
	if err != nil {
		return Found{}, fmt.Errorf("%s: %w", k.p.Name, err)
	}
	return f, nil
}

// ResolveDownloadItem is DownloadItem after the format's download
// resolution, which refreshes the format's derived work, such as a stored
// index, before the item is looked up. The download policy checks path as
// requested, before it is resolved, as the item routes' download does. The
// caller checks permission first, including formats whose metadata has
// repository-wide visibility.
func (k *Kit) ResolveDownloadItem(r *http.Request, path string) (Found, error) {
	q := RequestFrom(r)
	if err := q.download(path); err != nil {
		return Found{}, fmt.Errorf("%s: %w", k.p.Name, err)
	}
	return k.resolveFound(r, q, path)
}

// ResolveStoredItem is StoredItem after the format's download resolution,
// for a lookup whose answer does not serve the item.
func (k *Kit) ResolveStoredItem(r *http.Request, path string) (Found, error) {
	return k.resolveFound(r, RequestFrom(r), path)
}

func (k *Kit) resolveFound(r *http.Request, q Request, path string) (Found, error) {
	resolved, err := k.o.Items().Resolve(r.Context(), q.Repo, format.Download{Path: path})
	if err != nil {
		return Found{}, fmt.Errorf("%s: resolve %s: %w", k.p.Name, path, err)
	}
	return k.find(r, q, resolved)
}

// ServeItem answers GET or HEAD of the file at path in the request's
// repository through the item routes' download, so the download redirect
// policy and download counts apply. A caller that may not read path is
// refused before the item is looked up, so a refusal says nothing about
// whether it exists or how the repository is set (DV-057); then the
// download policy refuses path, whether it exists or not; a missing file,
// or a folder, answers 404.
func (k *Kit) ServeItem(w http.ResponseWriter, r *http.Request, path string) {
	k.serveItem(w, r, path, true)
}

// ServeMetadata answers GET or HEAD of the stored metadata document at
// path, such as a Go version's .info, as ServeItem answers a file but
// without the download policy that DownloadItem applies to files. Whether
// the policy refuses a metadata document at its own path is the protocol's
// to decide, with CheckDocument.
func (k *Kit) ServeMetadata(w http.ResponseWriter, r *http.Request, path string) {
	k.serveItem(w, r, path, false)
}

func (k *Kit) serveItem(w http.ResponseWriter, r *http.Request, path string, download bool) {
	// Through Virtual each member decides Read in the walk, so a caller
	// who may read only a member is served, and one who may read none gets
	// the walk's not-found (decision 0008, R3).
	if _, walk := RequestFrom(r).Source.(Virtual); !walk &&
		!k.Require(w, r, path, accessapi.ActionRead) {
		return
	}
	read, lookup := k.ReadMetadata, k.StoredItem
	if download {
		read, lookup = k.Read, k.DownloadItem
	}
	if _, ok := RequestFrom(r).Source.(ReadSource); ok {
		result, err := read(r, Resource(r, path, escapeResource(path)))
		if err != nil {
			k.Error(w, r, err)
			return
		}
		k.ServeResult(w, r, result)
		return
	}
	f, err := lookup(r, path)
	switch {
	case errors.As(err, new(*refusedError)):
		k.Error(w, r, err)
	case errors.Is(err, kernel.ErrNotFound) || err == nil && f.Item.Folder:
		k.Error(w, r, notFound())
	case err != nil:
		k.Error(w, r, err)
	default:
		k.o.ServeItem(w, r, f.Repo, f.Item)
	}
}

// ServeFound serves an already resolved file after checking Read and the
// download policy, against f's repository, for a file the protocol found
// without DownloadItem. A file a virtual repository's request found in a
// member is checked as the member request's would be. Signed downloads use the
// verified item so a concurrent overwrite cannot replace the bytes between
// checking the signed digest and opening the blob.
func (k *Kit) ServeFound(w http.ResponseWriter, r *http.Request, f Found) {
	if !can(r, f.Repo, f.Item.FullPath(), accessapi.ActionRead) {
		k.Error(w, r, refusal(r))
		return
	}
	q := RequestFrom(r)
	if q.Repo.Class == repo.Virtual && q.Repo.Key != f.Repo.Key {
		virtual := q.Repo
		q.virtual = &virtual
	}
	q.Repo = f.Repo
	if err := q.download(f.Item.FullPath()); err != nil {
		if !errors.As(err, new(*refusedError)) {
			err = notFound()
		}
		k.Error(w, r, err)
		return
	}
	k.o.ServeItem(w, r, f.Repo, f.Item)
}

// ServeFoundMetadata serves a stored metadata document the protocol found,
// such as a LuaRocks manifest, after checking Read against f's repository,
// without the download policy: ServeMetadata for a document already found.
func (k *Kit) ServeFoundMetadata(w http.ResponseWriter, r *http.Request, f Found) {
	if !can(r, f.Repo, f.Item.FullPath(), accessapi.ActionRead) {
		k.Error(w, r, refusal(r))
		return
	}
	k.o.ServeItem(w, r, f.Repo, f.Item)
}

func notFound() error { return apierror.New(http.StatusNotFound, "Could not find resource") }

// Store writes body at path in the request's repository through the item
// service, as the item routes' deploy does: the caller needs Write on
// path, and Delete too to replace a file. props are set on the file and
// declared is checked against its content under the repository's checksum
// policy. It returns the stored file, or the refusal to answer with Error.
// The request's repository is the target; the class gate admits only the
// classes a protocol serves, which in P7 hold their own items.
func (k *Kit) Store(
	r *http.Request,
	path string,
	body io.Reader,
	props model.Properties,
	declared kernel.Checksums,
) (model.Item, error) {
	ctx := r.Context()
	c := RequestFrom(r).Repo
	if c.Class == repo.Remote {
		return model.Item{}, apierror.New(
			http.StatusMethodNotAllowed,
			fmt.Sprintf("Cannot deploy to the remote repository '%s'", c.Key),
		)
	}
	if !can(r, c, path, accessapi.ActionWrite) {
		return model.Item{}, refusal(r)
	}
	p, _ := kernel.FromContext(ctx)
	existing, err := k.o.Store.Items().Get(ctx, c.Key, false, path)
	switch {
	case err == nil && !existing.Folder && item.OverwriteNeedsDelete(path) &&
		!can(r, c, path, accessapi.ActionDelete):
		// Overwriting replaces content, which needs the right to delete it.
		// The item routes word the refusal, as clients match its text.
		return model.Item{}, k.o.ItemError(ctx, "deploy", &item.OverwriteDeniedError{
			Repo: c.Key, Path: path, User: p.Name,
		})
	case err != nil && !errors.Is(err, kernel.ErrNotFound):
		return model.Item{}, fmt.Errorf("get item %s/%s: %w", c.Key, path, err)
	}
	it, err := k.o.Items().Deploy(ctx, item.Deploy{
		Target: k.writeTarget(c, path), Body: body, Declared: declared,
		Properties: props, By: p.Name,
	})
	if err != nil {
		return model.Item{}, k.o.ItemError(ctx, "deploy", err)
	}
	return it, nil
}

// StoreOnce is Store for a file that never changes once stored, such as a
// Go module version's .zip or .mod (decision 0035). The caller needs Write
// on path and never Delete, since nothing is replaced: the same content
// again only merges props into the stored file's properties, and other
// content is not written but refused with what differs returns for the
// stored file. Only the body's digest tells the two apart, so the body is
// committed to the blob store before the stored file is read; content left
// unreferenced is collected as an orphan.
func (k *Kit) StoreOnce(
	r *http.Request,
	path string,
	body io.Reader,
	props model.Properties,
	declared kernel.Checksums,
	differs func(stored model.Item) error,
) (model.Item, error) {
	ctx := r.Context()
	c := RequestFrom(r).Repo
	if c.Class == repo.Remote {
		return model.Item{}, apierror.New(
			http.StatusMethodNotAllowed,
			fmt.Sprintf("Cannot deploy to the remote repository '%s'", c.Key),
		)
	}
	if !can(r, c, path, accessapi.ActionWrite) {
		return model.Item{}, refusal(r)
	}
	p, _ := kernel.FromContext(ctx)
	d := item.Deploy{
		Target: k.writeTarget(c, path), Body: body, Declared: declared,
		Properties: props, By: p.Name,
	}
	svc := k.o.Items()
	info, err := svc.Upload(ctx, d)
	if err != nil {
		return model.Item{}, k.o.ItemError(ctx, "deploy", err)
	}
	// The item is stored inside the transaction below, where no worker may
	// run, so BEFORE_CREATE asks here, once the content is committed.
	if err := svc.GateCreate(ctx, d, info.Size, false); err != nil {
		return model.Item{}, k.o.ItemError(ctx, "deploy", err)
	}
	var published model.Item
	err = k.Tx(item.WithCreatesGated(ctx), func(ctx context.Context) error {
		r := r.WithContext(ctx)
		if !can(r, c, path, accessapi.ActionWrite) {
			return refusal(r)
		}
		var err error
		published, err = k.storeOnce(r, svc, d, info, differs)
		return err
	})
	if err != nil {
		return model.Item{}, err
	}
	return published, nil
}

func (k *Kit) storeOnce(r *http.Request, svc *item.Service, d item.Deploy, info blob.Info, differs func(model.Item) error) (model.Item, error) {
	ctx, c, path := r.Context(), d.Repo, d.Path
	stored, err := k.o.Store.Items().Get(ctx, c.Key, false, path)
	switch {
	case errors.Is(err, kernel.ErrNotFound) || err == nil && stored.Folder:
		// The item service refuses a file over a folder, as on any deploy.
		it, err := svc.DeployCommitted(ctx, d, info)
		if err != nil {
			return model.Item{}, k.o.ItemError(ctx, "deploy", err)
		}
		return it, nil
	case err != nil:
		return model.Item{}, fmt.Errorf("get item %s/%s: %w", c.Key, path, err)
	case stored.Actual.SHA256 != info.Digests.SHA256:
		return model.Item{}, k.o.ItemError(ctx, "deploy", differs(stored))
	}
	if len(d.Properties) > 0 {
		if err := svc.Annotate(ctx, c, stored, d.Properties, nil); err != nil {
			return model.Item{}, k.o.ItemError(ctx, "deploy", err)
		}
	}
	return stored, nil
}

// Upload streams body into the blob store under the request's repository's
// checksum policy and stores no item, for a protocol that learns where
// content goes only from the content, such as an npm publish, whose
// tarball may come before the fields that name its version. StoreNew then
// stores it; content no item comes to reference is collected as an orphan.
func (k *Kit) Upload(r *http.Request, body io.Reader) (blob.Info, error) {
	ctx := r.Context()
	c := RequestFrom(r).Repo
	if c.Class == repo.Remote {
		return blob.Info{}, apierror.New(
			http.StatusMethodNotAllowed,
			fmt.Sprintf("Cannot deploy to the remote repository '%s'", c.Key),
		)
	}

	info, err := k.o.Items().Upload(ctx, item.Deploy{
		Target: item.Target{Repo: RequestFrom(r).Repo}, Body: body,
	})
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return blob.Info{}, apierror.New(
				http.StatusRequestEntityTooLarge,
				"request body too large",
			)
		}
		return blob.Info{}, k.o.ItemError(ctx, "deploy", err)
	}
	return info, nil
}

// Blobs is the blob store Upload commits to, for a handler that reads
// what it uploaded before deciding where to store it.
func (k *Kit) Blobs() blob.Store { return k.o.Items().Blobs }

// StoreNew stores content Upload committed as a new file at path in the
// request's repository, with props and the checksums the client declared
// as its originals, which the caller has checked against info, and answers
// exists() when path already
// holds an item: a file published once and never replaced, such as an npm
// version's tarball (decision 0034). The caller needs Write on path, and
// never Delete. The item service checks the path inside the write's
// transaction and inserts through ItemStore.Create, so a concurrent
// publication cannot replace content after that check on any backend.
func (k *Kit) StoreNew(
	r *http.Request,
	path string,
	info blob.Info,
	props model.Properties,
	declared kernel.Checksums,
	exists func() error,
) (model.Item, error) {
	ctx := r.Context()
	c := RequestFrom(r).Repo
	if c.Class == repo.Remote {
		return model.Item{}, apierror.New(
			http.StatusMethodNotAllowed,
			fmt.Sprintf("Cannot deploy to the remote repository '%s'", c.Key),
		)
	}
	if !can(r, c, path, accessapi.ActionWrite) {
		return model.Item{}, refusal(r)
	}
	p, _ := kernel.FromContext(ctx)
	it, err := k.o.Items().DeployCommitted(ctx, item.Deploy{
		Target: k.writeTarget(c, path), Properties: props, By: p.Name,
		Declared: declared, IfAbsent: true,
	}, info)
	switch {
	case protectedFile(err):
		return model.Item{}, k.o.ItemError(ctx, "deploy", err)
	case errors.Is(err, item.ErrExists):
		return model.Item{}, exists()
	case err != nil:
		return model.Item{}, k.o.ItemError(ctx, "deploy", err)
	}
	return it, nil
}

// protectedFile reports whether err refuses a write for a file a promotion
// of a release bundle holds. A publish that never replaces a version meets
// it as item.ErrExists too, and answers it first: the format's own "this
// version exists" would send the publisher to delete a file that cannot
// be deleted.
func protectedFile(err error) bool {
	var protected *artifactsapi.ProtectedError
	return errors.As(err, &protected)
}

// Deploy answers a PUT whose body is the file to store at path, with the
// matrix parameters props and the checksums its X-Checksum headers declare
// (DeclaredChecksums), through Store: Created's answer, or the refusal.
// It reports whether the file was stored.
func (k *Kit) Deploy(
	w http.ResponseWriter,
	r *http.Request,
	path string,
	props model.Properties,
) (model.Item, bool) {
	middleware.ContentBody(r)
	it, err := k.Store(r, path, r.Body, props, DeclaredChecksums(r.Header))
	if err != nil {
		k.Error(w, r, err)
		return model.Item{}, false
	}
	k.Created(w, r, it)
	return it, true
}

// Created answers a deploy that stored it: 201 with its X-Checksum-Sha1,
// -Sha256 and -Md5 headers, which jf go-publish reads (research 26 section
// 3.1), and the item routes' deploy body when the server gives one
// (Options.Created).
func (k *Kit) Created(w http.ResponseWriter, r *http.Request, it model.Item) {
	SetChecksums(w.Header(), it.Actual)
	if k.o.Created != nil {
		k.o.Created(w, r, it)
		return
	}
	w.WriteHeader(http.StatusCreated)
}
