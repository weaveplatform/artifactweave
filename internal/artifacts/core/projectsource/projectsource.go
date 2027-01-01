package projectsource

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/repos"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/baseurl"
)

// Store is what the share checks and the in-process source read of the
// metadata store: the shared repository and its remote source identity.
type Store interface {
	Repos() port.RepoStore
	RemoteCache() port.RemoteCacheStore
}

// Shares checks a project-scoped remote against the share it reads
// through. Projects is the access module's projects contract; nil, which
// a server without projects passes, refuses every such read.
type Shares struct {
	Projects accessapi.Projects
	Store    Store
}

// Source admits a project-scoped remote's reads and serves them in
// process. Caller resolves the caller's current authority for a remote
// source check (remote.Authority.SourceCaller). Handler returns the router
// the reads run through, nil until the application has bound one: the
// router is built after the module, so the lookup is made per request.
type Source struct {
	Shares  Shares
	Caller  func(context.Context, kernel.Principal, bool) (accessapi.Decider, error)
	Handler func() *http.Handler
}

// Read admits q, a project-scoped remote's read, once the caller's
// own Read on it has been checked: the repository it reads must still be
// shared with its project in a proxied mode and connectable (decision 5:
// otherwise 403), and the read must not return to a remote it came through
// (decision 12). It fixes what the shared repository may do for this
// caller: fetch from its own upstream only for a READ_WRITE_PROXIED share
// and a caller with Write on the remote.
func (s Source) Read(ctx context.Context, q source.Request) (source.ProjectRead, error) {
	c := q.Repo
	p, ok := kernel.FromContext(ctx)
	if !ok {
		return source.ProjectRead{}, source.ErrDenied
	}
	chain, ok := source.NextChain(ctx, c.Key)
	if !ok {
		// A loop is a configuration fault no source settles; it answers as
		// a file that is not there, as a returning origin does [I].
		return source.ProjectRead{}, kernel.ErrNotFound
	}
	d, err := s.Caller(ctx, p, false)
	if err != nil {
		return source.ProjectRead{}, err
	}
	share, producer, err := s.Shares.Current(ctx, c)
	if err != nil {
		return source.ProjectRead{}, err
	}
	// Only a remote shared repository has an upstream to fetch from; a
	// local one gets no Write through the share, so a read-only POST that
	// a remote type sends (projectQueries) can never deploy into it.
	network := producer.Class == repo.Remote && share.Mode == repos.ShareReadWriteProxied && d.Allows(accessapi.ResourceArtifact,
		port.Target(c), q.Resource.Path, accessapi.ActionWrite)
	return source.ProjectRead{
		Consumer: c,
		Producer: port.Target(producer),
		Mode:     share.Mode, Revision: share.Revision, Network: network,
		Chain: chain, Subject: p, Access: d,
	}, nil
}

// Current is the current share of the repository c reads with c's
// project, and that repository; source.ErrDenied when c is disconnected. A
// shared repository that is itself a project-scoped remote must still be
// connected too, and so on up the chain: what c cached came through every
// share of it, so the loss of any one withholds it. The walk is bounded as
// a read's is (source.MaxProjectChain), and a loop ends it without an
// answer of its own, since the read then refuses it (source.NextChain).
func (s Shares) Current(ctx context.Context, c repo.Config) (accessapi.ProjectShare, repo.Config, error) {
	share, producer, err := s.connection(ctx, c)
	if err != nil {
		return accessapi.ProjectShare{}, repo.Config{}, err
	}
	_, err = chain(c, producer, func(at repo.Config) (repo.Config, error) {
		_, next, err := s.connection(ctx, at)
		return next, err
	})
	if err != nil {
		return accessapi.ProjectShare{}, repo.Config{}, err
	}
	return share, producer, nil
}

// chain is c, producer, which c reads, and each further repository a
// project-scoped one among them reads, as next gives it, up to
// source.MaxProjectChain remotes or the first that is met again.
func chain(c, producer repo.Config, next func(repo.Config) (repo.Config, error)) ([]repo.Config, error) {
	out := []repo.Config{c, producer}
	for at := producer; at.ProjectScoped() && len(out) <= source.MaxProjectChain; {
		if slices.ContainsFunc(out[:len(out)-1], func(c repo.Config) bool { return strings.EqualFold(c.Key, at.Key) }) {
			break
		}
		var err error
		if at, err = next(at); err != nil {
			return nil, err
		}
		out = append(out, at)
	}
	return out, nil
}

// Origin names what c reads through now, for the cache it fills
// (model.RemoteSourceState.CacheOrigin): the same for as long as no shared
// repository or project on the way is deleted and created again, moved or
// replaced by another, whatever becomes of the shares meanwhile, so a share
// taken away and given back finds its cache again. It is empty while c is
// disconnected. It takes no lock.
func (s Shares) Origin(ctx context.Context, c repo.Config) (string, error) {
	_, producer, err := s.connection(ctx, c)
	var line []repo.Config
	if err == nil {
		line, err = chain(c, producer, func(at repo.Config) (repo.Config, error) {
			_, next, err := s.connection(ctx, at)
			return next, err
		})
	}
	if errors.Is(err, source.ErrDenied) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	parts, err := s.incarnations(ctx, line, s.peek)
	if errors.Is(err, kernel.ErrNotFound) {
		// Deleted since its share was read.
		return "", nil
	}
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:]), nil
}

func (s Shares) peek(ctx context.Context, key string) (model.SourceIdentity, error) {
	state, err := s.Store.RemoteCache().PeekState(ctx, key)
	return state.Source, err //nolint:wrapcheck // incarnations names the operation
}

// incarnations are the keys and incarnations of each repository line reads
// through and of the projects at both ends of each step. identity reads a
// repository's.
func (s Shares) incarnations(
	ctx context.Context, line []repo.Config, identity func(context.Context, string) (model.SourceIdentity, error),
) ([]string, error) {
	var parts []string
	for n, producer := range line[1:] {
		consumer := line[n]
		id, err := identity(ctx, producer.Key)
		if err != nil {
			return nil, fmt.Errorf("shared repository incarnation: %w", err)
		}
		parts = append(parts, producer.Key, string(id.Repository), consumer.ProjectKey, producer.ProjectKey)
		for _, project := range []string{consumer.ProjectKey, producer.ProjectKey} {
			if project == "" || s.Projects == nil {
				continue
			}
			incarnation, err := s.Projects.Incarnation(ctx, project)
			if err != nil {
				return nil, fmt.Errorf("project incarnation: %w", err)
			}
			parts = append(parts, incarnation)
		}
	}
	return parts, nil
}

// connection is Current for c's own share alone.
func (s Shares) connection(ctx context.Context, c repo.Config) (accessapi.ProjectShare, repo.Config, error) {
	if s.Projects == nil || c.ProjectKey == "" {
		return accessapi.ProjectShare{}, repo.Config{}, source.ErrDenied
	}
	share, err := s.Projects.ProjectShare(ctx, c.UpstreamRepoKey, c.ProjectKey)
	if errors.Is(err, kernel.ErrNotFound) {
		return accessapi.ProjectShare{}, repo.Config{}, source.ErrDenied
	}
	if err != nil {
		return accessapi.ProjectShare{}, repo.Config{}, fmt.Errorf("project share: %w", err)
	}
	producer, err := s.Store.Repos().Get(ctx, c.UpstreamRepoKey)
	if errors.Is(err, kernel.ErrNotFound) {
		return accessapi.ProjectShare{}, repo.Config{}, source.ErrDenied
	}
	if err != nil {
		return accessapi.ProjectShare{}, repo.Config{}, fmt.Errorf("shared repository: %w", err)
	}
	if !repos.Connectable(producer, c.ProjectKey, c.PackageType, share) {
		return accessapi.ProjectShare{}, repo.Config{}, source.ErrDenied
	}
	return share, producer, nil
}

// Check is the share part of a project-scoped remote's
// revalidation: before lookup, before bytes leave and before a fill is
// kept, a remote whose project lost the share answers 403 (decision 5),
// and a share made again since the read was admitted supersedes it.
func (s Shares) Check(ctx context.Context, q source.Request, permit source.Permit) error {
	if !q.Repo.ProjectScoped() {
		return nil
	}
	share, _, err := s.Current(ctx, q.Repo)
	if err != nil {
		return err
	}
	if read, ok := permit.Project(); ok && read.Revision != share.Revision {
		return source.ErrSuperseded
	}
	return nil
}

// Narrow is d, the current decider of the caller of an in-process
// request a project-scoped remote made, narrowed to what the share and the
// caller's rights on that remote allow (source.ProjectDecider), once the
// share is still the one the read was admitted under. Outside such a
// request it is d.
func (s Shares) Narrow(ctx context.Context, p kernel.Principal, d accessapi.Decider) (accessapi.Decider, error) {
	in, ok := source.IncomingRead(ctx)
	if !ok {
		return d, nil
	}
	if in.Subject.Name != p.Name {
		return nil, source.ErrDenied
	}
	share, _, err := s.Current(ctx, in.Consumer)
	if err != nil {
		return nil, err
	}
	if share.Revision != in.Revision {
		return nil, source.ErrSuperseded
	}
	return source.ProjectDecider(d, in), nil
}

// Transport is the resolver's ProjectSource: the in-process transport
// and the revision of what a project-scoped remote's cached bytes depend on
// beyond its configuration. A shared repository or a project deleted and
// created again under the same key has a new incarnation, so nothing cached
// from the old one is served (#487).
func (s Source) Transport(ctx context.Context, c repo.Config) (http.RoundTripper, string, error) {
	producer, err := s.Shares.Store.Repos().Get(ctx, c.UpstreamRepoKey)
	if err != nil {
		return nil, "", fmt.Errorf("shared repository: %w", err)
	}
	parts, err := s.Shares.incarnations(ctx, []repo.Config{c, producer}, s.Shares.Store.RemoteCache().Source)
	if err != nil {
		return nil, "", err
	}
	if producer.ProjectScoped() {
		// What lies further on. The share check refuses the read when it is
		// disconnected, whatever the revision is.
		origin, err := s.Shares.Origin(ctx, producer)
		if err != nil {
			return nil, "", err
		}
		parts = append(parts, origin)
	}
	return projectTransport{handler: s.Handler}, strings.Join(parts, "\x00"), nil
}

// projectTransport hands a project-scoped remote's upstream requests to the
// shared repository's own routes on this server, as the read's caller with
// its narrowed decider (owner decision 1): every route, authorization and
// download check applies, and no token, credential or socket is used.
type projectTransport struct{ handler func() *http.Handler }

// errNoProjectRead refuses a request on the in-process transport that no
// project-scoped read admitted, or that leaves the shared repository.
var errNoProjectRead = errors.New("project source: request not admitted")

// errProjectPanic ends the body of an inner request whose handler panicked.
var errProjectPanic = errors.New("project source: handler panicked")

func (t projectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	read, ok := source.ProjectReadFrom(req.Context())
	if !ok || req.URL.Host != remote.ProjectSourceHost ||
		req.Method != http.MethodGet && req.Method != http.MethodHead && !projectQuery(read, req) {
		closeBody(req)
		return nil, errNoProjectRead
	}
	body, err := projectQueryBody(req)
	if err != nil {
		return nil, err
	}
	hp := t.handler()
	if hp == nil {
		return nil, source.ErrUnavailable
	}
	// The router reuses a routing context it finds in the request's
	// context, so the inner request starts from a context of its own,
	// which keeps only the outer request's cancellation.
	inner, cancel := context.WithCancel(context.Background())
	stop := context.AfterFunc(req.Context(), cancel)
	inner = accessapi.WithInternalCaller(inner, read.Subject, source.ProjectDecider(read.Access, read))
	inner = source.WithIncomingRead(inner, read)
	inner = withWaitsOf(inner, req.Context())
	in := &http.Request{
		Method: req.Method, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		URL:    &url.URL{Path: req.URL.Path, RawPath: req.URL.RawPath, RawQuery: req.URL.RawQuery},
		Header: projectHeaders(req.Header), Body: http.NoBody, ContentLength: int64(len(body)),
		Host: remote.ProjectSourceHost, RemoteAddr: "127.0.0.1:0",
	}
	if len(body) > 0 {
		in.Body = io.NopCloser(bytes.NewReader(body))
	}
	in.RequestURI = in.URL.RequestURI()
	in = in.WithContext(inner) //nolint:contextcheck // inner keeps req's cancellation through AfterFunc; see above
	pr, pw := io.Pipe()
	w := &pipeResponse{header: http.Header{}, started: make(chan struct{}), body: pw}
	go func() {
		defer func() {
			if v := recover(); v != nil {
				w.WriteHeader(http.StatusInternalServerError)
				_ = pw.CloseWithError(fmt.Errorf("%w: %v", errProjectPanic, v))
				return
			}
			w.WriteHeader(http.StatusOK)
			// A handler that stops because the caller left has not sent
			// everything, so its body must not end as a complete one does.
			// CloseWithError(nil) is Close.
			_ = pw.CloseWithError(req.Context().Err())
		}()
		(*hp).ServeHTTP(w, in)
	}()
	select {
	case <-w.started:
	case <-req.Context().Done():
	}
	// Checked after either case: a handler the cancellation stopped starts
	// an answer too, the 200 of one that wrote nothing, and select picks
	// at random when both are ready. That 200 would be an empty file.
	if err := req.Context().Err(); err != nil {
		cancel()
		stop()
		_ = pr.CloseWithError(err)
		return nil, fmt.Errorf("project source: %w", err)
	}
	length := int64(-1)
	if n, err := strconv.ParseInt(w.sent.Get("Content-Length"), 10, 64); err == nil && n >= 0 {
		length = n
	}
	if req.Method == http.MethodHead {
		length = max(length, 0)
	}
	return &http.Response{
		Status:     strconv.Itoa(w.status) + " " + http.StatusText(w.status),
		StatusCode: w.status, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: w.sent, ContentLength: length, Request: req,
		Body: &projectBody{PipeReader: pr, done: func() { stop(); cancel() }},
	}, nil
}

// projectHeaders are the headers of the inner request: those the client
// layer sent for the exchange, without credentials or the origin markers
// (the chain guards the in-process hops), with the base URL the shared
// repository writes into links and the request to stream rather than
// redirect, which keeps the bytes inside the registry (decision 9).
func projectHeaders(h http.Header) http.Header {
	out := h.Clone()
	for _, name := range []string{
		"Authorization", "Cookie", "Proxy-Authorization",
		remote.OriginatedHeader, remote.OriginHeader,
	} {
		out.Del(name)
	}
	out.Set(baseurl.OverrideHeader, remote.ProjectSourceBase)
	out.Set("X-JFrog-Download-Redirect-To", "None")
	return out
}

// projectQueries are the POST requests a remote of a package type sends
// its upstream that only read: Git LFS's batch request, which a download
// starts with, and the AI editor extension gallery's query. Every other
// POST, and every PUT or DELETE, could change the shared repository, which
// a project-scoped remote never does (share-repositories-across-multiple-
// projects.md: no deploy through it).
var projectQueries = map[repo.PackageType]string{
	repo.GitLFS:             "/objects/batch",
	repo.AIEditorExtensions: "/extensionquery",
}

// maxProjectQuery bounds a read-only POST body: both are small JSON
// documents, and the transport holds the body to replay it in process.
const maxProjectQuery = 1 << 20

// projectQuery reports whether req is the read-only POST of read's remote
// type, under the shared repository's own root.
func projectQuery(read source.ProjectRead, req *http.Request) bool {
	suffix, ok := projectQueries[read.Consumer.PackageType]
	if !ok || req.Method != http.MethodPost {
		return false
	}
	root, err := url.Parse(remote.SourceURL(read.Consumer))
	return err == nil && req.URL.Path == strings.TrimSuffix(root.Path, "/")+suffix
}

// projectQueryBody reads and closes req's body, at most maxProjectQuery
// bytes; a GET or HEAD has none worth sending.
func projectQueryBody(req *http.Request) ([]byte, error) {
	defer closeBody(req)
	if req.Method != http.MethodPost || req.Body == nil {
		return nil, nil
	}
	b, err := io.ReadAll(io.LimitReader(req.Body, maxProjectQuery+1))
	if err != nil {
		return nil, fmt.Errorf("project source query: %w", err)
	}
	if len(b) > maxProjectQuery {
		return nil, errNoProjectRead
	}
	return b, nil
}

func closeBody(req *http.Request) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
}

// pipeResponse is the inner request's response writer: it passes the
// status and headers on once written and streams the body through a pipe,
// so a large file is never held in memory.
type pipeResponse struct {
	header  http.Header
	sent    http.Header
	status  int
	once    sync.Once
	started chan struct{}
	body    *io.PipeWriter
}

func (w *pipeResponse) Header() http.Header { return w.header }

func (w *pipeResponse) WriteHeader(status int) {
	if status < http.StatusOK {
		return
	}
	w.once.Do(func() {
		w.status, w.sent = status, w.header.Clone()
		close(w.started)
	})
}

func (w *pipeResponse) Write(b []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	n, err := w.body.Write(b)
	if err != nil {
		return n, fmt.Errorf("project source body: %w", err)
	}
	return n, nil
}

// Flush has nothing to flush: each Write reaches the reader at once.
func (*pipeResponse) Flush() {}

type projectBody struct {
	*io.PipeReader
	done func()
}

func (b *projectBody) Close() error {
	err := b.PipeReader.Close()
	b.done()
	return err //nolint:wrapcheck // the pipe's own error
}
