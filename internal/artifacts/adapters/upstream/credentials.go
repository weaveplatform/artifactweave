package upstream

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/net/http/httpguts"
	"golang.org/x/net/publicsuffix"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/kernel/wire"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/outbound"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
)

// ResolverOptions is trusted application configuration, never upstream metadata.
// RootCAsPEM augments system trust. AllowedPrivateOrigins grants exact additional
// authorities private-network access without authorizing credential forwarding.
// LookupIP is injectable for deterministic DNS/rebinding tests; nil uses net.Resolver.
type ResolverOptions struct {
	Revocation *revocation.Set
	// RevisionKey is trusted, stable application key material for installations
	// without a master key. It never comes from a repository or HTTP request.
	RevisionKey           []byte
	RootCAsPEM            []byte
	AllowedPrivateOrigins []string
	LookupIP              func(context.Context, string) ([]net.IPAddr, error)
	// Certificates reads the client TLS certificate, private key unsealed,
	// that a remote names in clientTlsCertificate. The resolver reads it only
	// for such a remote, so it must be set wherever a remote can name one.
	// Any error it returns fails that remote's options with ErrConfiguration,
	// except an ended context, which fails them as a request error.
	Certificates accessapi.Keys
	// ProjectSource is the in-process upstream of a project-scoped remote
	// (#487): the transport that hands its requests to the shared
	// repository's own routes on this server, and the revision of what the
	// remote's cached bytes depend on beyond its configuration, the shared
	// repository's and the projects' incarnations. Nil fails every
	// project-scoped remote's options with ErrConfiguration.
	ProjectSource func(context.Context, repo.Config) (http.RoundTripper, string, error)
}

// ResolverStore is what Resolver reads: the stored repository (its sealed
// credentials, headers and security settings, which the store unseals on
// read) and the proxy configuration documents. Each composite store in
// app is a ResolverStore.
type ResolverStore interface {
	Repos() port.RepoStore
	Configs() configdoc.ConfigStore
}

// Resolver turns a stored repository configuration into the transport's
// remote.Options: its sealed credentials, headers, cookies, client
// certificate and proxy, the destination policy, and the credential
// revision that fences the remote cache against credential changes. It is
// safe for concurrent use.
type Resolver struct {
	store   ResolverStore
	key     []byte
	roots   *x509.CertPool
	options ResolverOptions
}

// NewResolver returns the resolver over st. The credential revision key is
// derived from keyring when there is one, else it is opts.RevisionKey, which
// must then be at least 32 bytes and not all zero; otherwise, without a
// store, or with an AllowedPrivateOrigins entry that is no checked URL, it
// answers remote.ErrConfiguration. Root certificates that cannot be loaded
// answer remote.ErrSecurity.
func NewResolver(
	st ResolverStore,
	keyring *crypt.Keyring,
	opts ResolverOptions,
) (*Resolver, error) {
	if st == nil || keyring == nil && len(opts.RevisionKey) < 32 {
		return nil, remote.ErrConfiguration
	}
	key := bytes.Clone(opts.RevisionKey)
	if keyring != nil {
		key = keyring.Derive("remote-source-revision")
	}
	if bytes.Equal(key, make([]byte, len(key))) {
		return nil, remote.ErrConfiguration
	}
	opts.RevisionKey = nil
	opts.RootCAsPEM = bytes.Clone(opts.RootCAsPEM)
	opts.AllowedPrivateOrigins = append([]string(nil), opts.AllowedPrivateOrigins...)
	sort.Strings(opts.AllowedPrivateOrigins)
	if opts.LookupIP == nil {
		opts.LookupIP = net.DefaultResolver.LookupIPAddr
	}
	var roots *x509.CertPool
	if len(opts.RootCAsPEM) > 0 {
		var err error
		roots, err = x509.SystemCertPool()
		if err != nil {
			return nil, remote.ErrSecurity
		}
		if !roots.AppendCertsFromPEM(opts.RootCAsPEM) {
			return nil, remote.ErrSecurity
		}
	}
	for _, raw := range opts.AllowedPrivateOrigins {
		if _, err := remote.CheckedURL(raw); err != nil {
			return nil, remote.ErrConfiguration
		}
	}
	return &Resolver{
		store:   st,
		key:     key,
		roots:   roots,
		options: opts,
	}, nil
}

// Options reloads sealed secrets through the store, rather than treating an API's
// masked view as usable credentials. A stale non-secret configuration fails closed.
// Revision is a stable HMAC of source-affecting settings, not cache/access policy.
func (r *Resolver) Options(ctx context.Context, c repo.Config) (remote.Options, error) {
	stored, err := r.store.Repos().Get(ctx, c.Key)
	if err != nil {
		return remote.Options{}, configurationError(err)
	}
	// A request hands on a project-scoped remote's configuration with its
	// derived upstream settings (remote.SourceConfig), which are not saved.
	a, _ := json.Marshal(repo.Masked(remote.SourceConfig(c)))
	b, _ := json.Marshal(repo.Masked(remote.SourceConfig(stored)))
	if !bytes.Equal(a, b) || stored.Class != repo.Remote {
		return remote.Options{}, remote.ErrConfiguration
	}
	if stored.ProjectScoped() {
		return r.projectOptions(ctx, stored)
	}
	base, err := remote.CheckedURL(stored.URL)
	if err != nil {
		//nolint:wrapcheck // preserves upstream error identity
		return remote.Options{}, err
	}
	if err := checkHeaders(stored.CustomHTTPHeaders); err != nil {
		return remote.Options{}, err
	}
	selected, err := r.proxy(ctx, stored)
	if err != nil {
		return remote.Options{}, err
	}
	proxy, proxyDoc := selected.url, selected.document
	var proxyConfig wire.ProxyConfiguration
	if proxy != nil && json.Unmarshal(proxyDoc.Document, &proxyConfig) != nil {
		return remote.Options{}, remote.ErrConfiguration
	}
	redirectHosts, err := outbound.ProxyRedirectHosts(proxyConfig.RedirectedToHosts)
	if err != nil {
		return remote.Options{}, remote.ErrConfiguration
	}
	policy := &destinationPolicy{
		private: map[string]bool{remote.Origin(base): true},
		lookup:  r.options.LookupIP,
	}
	configuredOrigins := append(sourceEndpoints(stored), r.options.AllowedPrivateOrigins...)
	for _, raw := range configuredOrigins {
		u, parseErr := remote.CheckedURL(raw)
		if parseErr != nil {
			return remote.Options{}, remote.ErrConfiguration
		}
		policy.private[remote.Origin(u)] = true
	}
	if proxy != nil {
		policy.private[remote.Origin(proxy)] = true
	}
	identity, err := r.certificate(ctx, stored.ClientTLSCertificate)
	if err != nil {
		return remote.Options{}, err
	}
	var certificate tls.Certificate
	if stored.ClientTLSCertificate != "" {
		certificate, err = tls.X509KeyPair([]byte(identity.PEM), []byte(identity.PrivateKey))
		if err != nil {
			return remote.Options{}, remote.ErrSecurity
		}
	}
	secure := &sourceSecurity{
		base:   base,
		config: stored,
		policy: policy,
		proxy:  proxy,
		ntlm:   selected.ntlm,
		roots:  r.roots, revocation: r.options.Revocation,
		certificate:        certificate,
		proxyRedirectHosts: redirectHosts,
		proxyDomain:        proxyConfig.Domain,
	}
	projection := sourceSettings(stored)
	inputs := []any{
		projection,
		proxyDoc.Document,
		proxyDoc.Secrets,
		identity.PEM,
		identity.PrivateKey,
		r.options.RootCAsPEM,
		r.options.AllowedPrivateOrigins,
		"destination-policy-v1",
	}
	mac := hmac.New(sha256.New, r.key)
	encoded, _ := json.Marshal(inputs)
	_, _ = mac.Write(encoded)
	opts := remote.Options{
		ProxyURL: proxy, Revision: hex.EncodeToString(mac.Sum(nil)),
		TLSConfig: r.options.Revocation.Apply(&tls.Config{MinVersion: tls.VersionTLS12, RootCAs: r.roots}, "upstream"),
		Prepare:   secure.prepare, CheckURL: secure.checkURL,
		WrapTransport: secure.transport,
	}
	if enabled(stored.EnableCookieManagement) {
		jar, _ := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
		opts.Jar = jar
	}
	return opts, nil
}

// projectOptions are the options of a project-scoped remote, which has no
// URL, credentials, proxy or certificate of its own (#487): every request
// goes through the in-process transport, and only to the shared
// repository's routes under remote.ProjectSourceBase, which is what
// CheckURL admits for the absolute links in what they answer.
func (r *Resolver) projectOptions(ctx context.Context, stored repo.Config) (remote.Options, error) {
	if r.options.ProjectSource == nil {
		return remote.Options{}, remote.ErrConfiguration
	}
	transport, revision, err := r.options.ProjectSource(ctx, stored)
	if err != nil {
		return remote.Options{}, configurationError(err)
	}
	base, err := remote.CheckedURL(remote.SourceURL(stored))
	if err != nil {
		return remote.Options{}, remote.ErrConfiguration
	}
	check := func(_ context.Context, u *url.URL) error {
		if u == nil || remote.Origin(u) != remote.Origin(base) || u.User != nil {
			return remote.ErrSecurity
		}
		return nil
	}
	mac := hmac.New(sha256.New, r.key)
	encoded, _ := json.Marshal([]any{sourceSettings(stored), stored.UpstreamRepoKey, revision, "project-source-v1"})
	_, _ = mac.Write(encoded)
	return remote.Options{
		Revision: hex.EncodeToString(mac.Sum(nil)),
		CheckURL: check,
		Prepare:  func(*http.Request) error { return nil },
		CheckRedirect: func(req *http.Request, _ []*http.Request) error {
			return check(req.Context(), req.URL)
		},
		WrapTransport: func(*http.Transport) (http.RoundTripper, func()) {
			return transport, func() {}
		},
	}, nil
}

// configurationError is err, a failed read of what a remote's options are
// built from, as Resolver answers it: an ended context as a request error,
// anything else as remote.ErrConfiguration. A statement the store failed to
// run (kernel.ErrStore) keeps its error behind that answer, which StoreFault
// returns.
func configurationError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return safeError(err)
	}
	if errors.Is(err, kernel.ErrStore) {
		return &storeFault{cause: err}
	}
	return remote.ErrConfiguration
}

// storeFault is remote.ErrConfiguration for options the store failed to
// read, with the store's error. It reads as that error and is it, and does
// not unwrap to the store's: a caller that maps the failure, such as
// remote.PolicyError at the start of a read, answers it as before, and
// only one that asks StoreFault answers it as the server's fault
// (https://github.com/weaveplatform/artifactweave/issues/1489).
type storeFault struct{ cause error }

func (e *storeFault) Error() string { return remote.ErrConfiguration.Error() }

func (e *storeFault) Is(target error) bool { return target == remote.ErrConfiguration }

// StoreFault is the store's error behind err, an error of Resolver.Options,
// when the options failed because a statement the store ran failed
// (kernel.ErrStore), and nil otherwise.
func StoreFault(err error) error {
	var fault *storeFault
	if errors.As(err, &fault) {
		return fault.cause
	}
	return nil
}

func (r *Resolver) certificate(ctx context.Context, alias string) (accessapi.Certificate, error) {
	if alias == "" {
		return accessapi.Certificate{}, nil
	}
	cert, err := r.options.Certificates.Certificate(ctx, alias)
	if err != nil {
		return accessapi.Certificate{}, configurationError(err)
	}
	return cert, nil
}

type proxySelection struct {
	url      *url.URL
	document configdoc.ConfigDocument
	ntlm     *outbound.NTLMProxy
}

func (r *Resolver) proxy(
	ctx context.Context,
	c repo.Config,
) (proxySelection, error) {
	if enabled(c.DisableProxy) {
		return proxySelection{}, nil
	}
	var doc configdoc.ConfigDocument
	if c.Proxy != "" {
		var err error
		doc, err = r.store.Configs().Get(ctx, configdoc.ConfigProxy, c.Proxy)
		if err != nil {
			return proxySelection{}, configurationError(err)
		}
	} else {
		docs, err := r.store.Configs().List(ctx, configdoc.ConfigProxy)
		if err != nil {
			return proxySelection{}, configurationError(err)
		}
		for _, candidate := range docs {
			var p wire.ProxyConfiguration
			if json.Unmarshal(candidate.Document, &p) != nil {
				return proxySelection{}, remote.ErrConfiguration
			}
			if candidate.Enabled && p.PlatformDefault && proxyService(p.Services) {
				if doc.Key != "" {
					return proxySelection{}, remote.ErrConfiguration
				}
				doc = candidate
			}
		}
		if doc.Key == "" {
			return proxySelection{}, nil
		}
	}
	var p wire.ProxyConfiguration
	if !doc.Enabled || json.Unmarshal(doc.Document, &p) != nil || p.Port < 1 || p.Port > 65535 {
		return proxySelection{}, remote.ErrConfiguration
	}
	host := p.Host
	if !strings.Contains(host, "://") {
		host = "http://" + host
	}
	u, err := remote.CheckedURL(host)
	if err != nil || u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Port() != "" {
		return proxySelection{}, remote.ErrConfiguration
	}
	u.Host = net.JoinHostPort(u.Hostname(), strconv.Itoa(p.Port))
	u.Path = ""
	if p.Username != "" || doc.Secrets["password"] != "" {
		u.User = url.UserPassword(p.Username, doc.Secrets["password"])
	}
	var ntlm *outbound.NTLMProxy
	if p.Domain != "" || p.NTHost != "" {
		ntlm, err = outbound.NewNTLMProxy(p.Username, doc.Secrets["password"], p.Domain, p.NTHost)
		if err != nil {
			return proxySelection{}, remote.ErrConfiguration
		}
	}
	return proxySelection{url: u, document: doc, ntlm: ntlm}, nil
}

func proxyService(services []string) bool {
	if len(services) == 0 {
		return true
	}
	for _, service := range services {
		if service == "jfrt" {
			return true
		}
	}
	return false
}

func checkHeaders(headers []repo.CustomHTTPHeader) error {
	for _, header := range headers {
		name := http.CanonicalHeaderKey(header.Name)
		if !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(header.Value) {
			return remote.ErrConfiguration
		}
		switch name {
		case "Host",
			"Proxy-Authorization",
			"Cookie",
			"Set-Cookie",
			"Connection",
			"Proxy-Connection",
			"Content-Length",
			"Transfer-Encoding",
			"Te",
			"Trailer",
			"Upgrade":
			return remote.ErrConfiguration
		}
	}
	return nil
}

// Keep cache policy and authorization out of source identity: policy changes fence
// publication separately and must not discard valid immutable bytes (#619).
func sourceSettings(c repo.Config) repo.Config {
	return repo.Config{
		URL:                       c.URL,
		Username:                  c.Username,
		Password:                  c.Password,
		Proxy:                     c.Proxy,
		DisableProxy:              c.DisableProxy,
		AllowAnyHostAuth:          c.AllowAnyHostAuth,
		EnableCookieManagement:    c.EnableCookieManagement,
		EnableTokenAuthentication: c.EnableTokenAuthentication,
		ClientTLSCertificate:      c.ClientTLSCertificate,
		CustomHTTPHeaders:         c.CustomHTTPHeaders,
		QueryParams:               c.QueryParams,
		PropagateQueryParams:      c.PropagateQueryParams,
		DisableURLNormalization:   c.DisableURLNormalization,
		PyPIRegistryURL:           c.PyPIRegistryURL,
		PyPIRepositorySuffix:      c.PyPIRepositorySuffix,
		FeedContextPath:           c.FeedContextPath,
		DownloadContextPath:       c.DownloadContextPath,
		V3FeedURL:                 c.V3FeedURL,
		SymbolServerURL:           c.SymbolServerURL,
		BowerRegistryURL:          c.BowerRegistryURL,
		GitRegistryURL:            c.GitRegistryURL,
		ComposerRegistryURL:       c.ComposerRegistryURL,
		PodsSpecsRepoURL:          c.PodsSpecsRepoURL,
		PodsCdnURL:                c.PodsCdnURL,
		P2ChildOrigins:            c.P2ChildOrigins,
		ChartsBaseURL:             c.ChartsBaseURL,
		TerraformRegistryURL:      c.TerraformRegistryURL,
		TerraformProvidersURL:     c.TerraformProvidersURL,
		VCSType:                   c.VCSType,
		VCSGitProvider:            c.VCSGitProvider,
		VCSGitDownloadURL:         c.VCSGitDownloadURL,
		DockerProjectID:           c.DockerProjectID,
	}
}

// Explicit repository endpoints are operator configuration, unlike URLs returned
// in downloaded metadata. They grant network access but not credential forwarding.
func sourceEndpoints(c repo.Config) []string {
	urls := make([]string, 0, 12+len(c.P2ChildOrigins))
	urls = append(urls,
		c.PyPIRegistryURL,
		c.V3FeedURL,
		c.SymbolServerURL,
		c.ChartsBaseURL,
		c.TerraformRegistryURL,
		c.TerraformProvidersURL,
		c.VCSGitDownloadURL,
		c.BowerRegistryURL,
		c.GitRegistryURL,
		c.ComposerRegistryURL,
		c.PodsSpecsRepoURL,
		c.PodsCdnURL,
	)
	urls = append(urls, c.P2ChildOrigins...)
	result := make([]string, 0, len(urls))
	for _, u := range urls {
		if u != "" {
			result = append(result, u)
		}
	}
	return result
}
