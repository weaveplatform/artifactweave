package runctx

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/platform/outbound"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
	"github.com/weaveplatform/artifactweave/internal/workers/core/definitions"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// The texts a context call rejects with. They reach the script as the
// message of the Error its promise rejects with or its getter throws, so
// none carries a value, a URL or an address. JFrog documents none of them:
// each is artifactweave's own [I].
const (
	// MsgTokenUnavailable: no token can be issued for the worker's creator,
	// who no longer exists, is disabled or is API-restricted.
	MsgTokenUnavailable = "the platform token is unavailable"
	// MsgNotReady: the server has not bound its handler yet.
	MsgNotReady = "the platform client is not ready"
	// MsgWriteRefused: a test run sent a platformHttp method that may write
	// (baseline rule 13). EXE-02 relies on it.
	MsgWriteRefused = "writes are refused in a test run"
	// MsgForeignURL: a platformHttp endpoint that is not on this instance.
	MsgForeignURL = "only this platform's API can be called"
	// MsgHostRefused: an axios URL outside the allow-list, or one that
	// reaches loopback, link-local, metadata or this instance.
	MsgHostRefused = "host is not allowed"
	// MsgResponseTooLarge: a response body over MaxResponse (DV-214).
	MsgResponseTooLarge = "response too large"
	// MsgNetwork: an axios request that failed without a response; axios's
	// own text for it.
	MsgNetwork = "Network Error"
	// MsgTimeout: an axios request that ran out of the execution's time.
	MsgTimeout = "timeout exceeded"
	// MsgSecretsUnavailable: the worker's secrets could not be read.
	MsgSecretsUnavailable = "the worker's secrets are unavailable"
	// MsgForgetBusy: the fire-and-forget pool stayed full until the
	// execution ran out of time.
	MsgForgetBusy = "too many requests in flight"
)

// The errors a context call rejects with, each carrying its Msg text, so the
// engine and tests match them with errors.Is.
var (
	ErrTokenUnavailable   = errors.New(MsgTokenUnavailable)
	ErrNotReady           = errors.New(MsgNotReady)
	ErrWriteRefused       = errors.New(MsgWriteRefused)
	ErrForeignURL         = errors.New(MsgForeignURL)
	ErrHostRefused        = errors.New(MsgHostRefused)
	ErrResponseTooLarge   = errors.New(MsgResponseTooLarge)
	ErrNetwork            = errors.New(MsgNetwork) //nolint:staticcheck // axios's own text, capital included
	ErrTimeout            = errors.New(MsgTimeout)
	ErrSecretsUnavailable = errors.New(MsgSecretsUnavailable)
	ErrForgetBusy         = errors.New(MsgForgetBusy)
	errBadConfig          = errors.New("the axios request config is not an object")
	// ErrConfiguration refuses a base URL or allow-list entry New cannot
	// use; app's config refuses the same ones at load.
	ErrConfiguration = errors.New("runctx: invalid configuration")
)

// MaxResponse bounds the response body a platformHttp or axios call
// returns to a script. It is the frame cap of the helper protocol
// (sandbox.MaxFrame, 8 MiB), which a reply must fit; core may not import
// that adapter, so a test holds the two equal.
const MaxResponse = 8 << 20

// replyReserve is room in a frame for the Reply's own members around the
// encoded value: its type, execution ID and call ID.
const replyReserve = 1 << 10

const (
	// maxClients bounds the outbound clients kept, one per origin.
	maxClients = 64
	// maxForget bounds the fire-and-forget requests in flight across the
	// server.
	maxForget = 32
	// forgetTimeout bounds one fire-and-forget request: JFrog's default
	// execution timeout, since the request outlives the execution.
	forgetTimeout = 20 * time.Second
	// socketTimeout is each outbound client's inactivity limit; the
	// execution's deadline bounds a whole request.
	socketTimeout = 20 * time.Second
	// tokenGrace is how long a platformToken outlives the execution's
	// deadline, so a request sent just before the deadline is not refused
	// for an expired token mid-flight. The token is revoked when the
	// execution ends anyway.
	tokenGrace = time.Minute
)

// Deps are what every execution's services share.
type Deps struct {
	Revocation *revocation.Set
	// Tokens issues and revokes the platformToken; nil makes it
	// unavailable.
	Tokens accessapi.Tokens
	// Identity tells whether the worker's creator still exists and may act.
	// A token for a name no stored account has would act as a transient
	// user through the auto-join groups, so without Identity no token is
	// issued.
	Identity accessapi.Identity
	// Store reads the worker's saved secrets. Its Workers is called only
	// when a script asks for a secret.
	Store interface{ Workers() port.WorkerStore }
	// BaseURL is the instance's base URL (base_url): context.baseUrl, the
	// origin platformHttp accepts and the origin axios refuses. Empty
	// leaves baseUrl empty; platformHttp then accepts paths only.
	BaseURL string
	// AllowList is workers.http_allow_list.
	AllowList []string
	Log       *slog.Logger

	// lookup resolves host names for axios; nil uses the system resolver.
	// Tests inject one to point a name at a test server or at loopback.
	lookup func(context.Context, string) ([]net.IPAddr, error)
	// loopbackOK lets axios reach loopback and treats every allow-listed
	// origin as granted private addresses, so a test can reach an
	// httptest server; production never sets it.
	loopbackOK bool
}

// Runtime holds what outlives one execution: the platform handler, the
// outbound clients and the fire-and-forget pool. Services builds one
// execution's port.ContextServices over it.
type Runtime struct {
	deps    Deps
	base    *url.URL // nil without BaseURL
	grants  []grant
	handler atomic.Pointer[http.Handler]

	clients *clientCache
	forget  chan struct{} // a slot per request in flight
	life    context.Context
	stop    context.CancelFunc
	// mu orders scheduling against Close, so no request is added to wg
	// once Close waits on it.
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

// New validates d without I/O and starts no goroutine.
func New(d Deps) (*Runtime, error) {
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	if d.lookup == nil {
		d.lookup = net.DefaultResolver.LookupIPAddr
	}
	r := &Runtime{deps: d, forget: make(chan struct{}, maxForget)}
	if d.BaseURL != "" {
		u, err := url.Parse(d.BaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("%w: base URL %q is not an absolute http or https URL", ErrConfiguration, d.BaseURL)
		}
		r.base = u
	}
	grants, err := parseAllowList(d.AllowList)
	if err != nil {
		return nil, err
	}
	r.grants = grants
	r.clients = newClientCache(maxClients)
	r.life, r.stop = context.WithCancel(context.Background())
	return r, nil
}

// SetPlatformHandler binds the router platformHttp calls in-process. The
// router is built after the modules, so app binds it once built and before
// the server listens; until then platformHttp rejects with MsgNotReady.
func (r *Runtime) SetPlatformHandler(h http.Handler) {
	if h == nil {
		r.handler.Store(nil)
		return
	}
	r.handler.Store(&h)
}

// BaseURL returns context.baseUrl.
func (r *Runtime) BaseURL() string { return r.deps.BaseURL }

// Close stops the fire-and-forget requests, waits for them and closes the
// outbound clients. Executions must have ended.
func (r *Runtime) Close() {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.stop()
	r.wg.Wait()
	r.clients.closeAll()
}

// Execution is what one execution's services are built from.
type Execution struct {
	// Worker is the worker that runs: its Key, Action and CreatedBy. A test
	// of unsaved code has no Key.
	Worker model.Worker
	// Caller is the user a test of unsaved code runs as; a saved worker's
	// token is its creator's.
	Caller string
	// Test marks a test run: platformHttp may only read, and StagedSecrets
	// apply.
	Test bool
	// Deadline ends the execution; zero means no deadline.
	Deadline time.Time
	// Chain is the workers whose executions led to this one, outermost
	// first, without this worker.
	Chain workersapi.Chain
	// StagedSecrets are a test request's secrets, applied in order over
	// the saved ones.
	StagedSecrets []definitions.Entry
	// SharedChain is the JFrog Chain whose shared secrets the execution
	// reads under the worker's own; empty for none. It is not Chain, the
	// call chain.
	SharedChain string
	// Protect registers a secret for output redaction before a context call uses it.
	// Concurrent context calls may invoke it concurrently.
	Protect func(string)
}

// Services returns the context services of one execution. The engine calls
// Close when the execution ends.
func (r *Runtime) Services(e Execution) *Services {
	chain := e.Chain
	if e.Worker.Key != "" {
		chain = append(append(workersapi.Chain{}, e.Chain...), e.Worker.Key)
	}
	return &Services{r: r, exec: e, chain: chain}
}

// grant is one workers.http_allow_list entry.
type grant struct {
	host     string // lower case, no trailing dot
	wildcard bool   // *.host: subdomains of host only
	port     string // "" for any port
	origin   string // an exact-origin entry's outbound.Origin
}

// parseAllowList reads the entries config accepted: host, host:port,
// *.domain and an exact origin (scheme://host[:port]).
func parseAllowList(entries []string) ([]grant, error) {
	out := make([]grant, 0, len(entries))
	for _, e := range entries {
		if strings.Contains(e, "://") {
			u, err := url.Parse(e)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
				(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.User != nil {
				return nil, fmt.Errorf("%w: allow-list entry %q is not an origin", ErrConfiguration, e)
			}
			out = append(out, grant{origin: outbound.Origin(u)})
			continue
		}
		g := grant{host: e}
		if h, p, err := net.SplitHostPort(e); err == nil {
			g.host, g.port = h, p
		}
		if rest, ok := strings.CutPrefix(g.host, "*."); ok {
			g.host, g.wildcard = rest, true
		}
		g.host = strings.TrimSuffix(strings.ToLower(g.host), ".")
		if g.host == "" {
			return nil, fmt.Errorf("%w: allow-list entry %q has no host", ErrConfiguration, e)
		}
		out = append(out, g)
	}
	return out, nil
}

// allowed reports whether u is on the allow-list, and whether an
// exact-origin entry grants its private addresses.
func (r *Runtime) allowed(u *url.URL) (ok, private bool) {
	origin := outbound.Origin(u)
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	for _, g := range r.grants {
		switch {
		case g.origin != "":
			if g.origin == origin {
				return true, true
			}
		case g.port != "" && g.port != portOf(u):
		case g.wildcard:
			if strings.HasSuffix(host, "."+g.host) {
				ok = true
			}
		case host == g.host:
			ok = true
		}
	}
	return ok, false
}

// portOf is u's port, the scheme's default when it names none.
func portOf(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

// errLoopback marks a lookup that answered a loopback address.
var errLoopback = errors.New("runctx: loopback address")

// refusedKey carries a request's loopback flag through outbound's lookup.
type refusedKey struct{}

// resolve is the lookup every outbound policy uses: the configured one,
// refusing any loopback answer. outbound grants an exact origin its private
// addresses, loopback among them; a worker must never reach loopback, and
// checking each answer at dial time keeps a name that rebinds to loopback
// out too. It flags the refusal on the request's context, since outbound
// reports a failed lookup only as a connection error.
func (r *Runtime) resolve(ctx context.Context, host string) ([]net.IPAddr, error) {
	ips, err := r.deps.lookup(ctx, host)
	if err != nil || r.deps.loopbackOK {
		return ips, err //nolint:wrapcheck // outbound classifies it
	}
	for _, ip := range ips {
		if ip.IP.IsLoopback() {
			if flag, ok := ctx.Value(refusedKey{}).(*atomic.Bool); ok {
				flag.Store(true)
			}
			return nil, errLoopback
		}
	}
	return ips, nil
}
