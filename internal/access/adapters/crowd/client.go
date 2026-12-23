package crowd

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/core/crowd"
	"github.com/weaveplatform/artifactweave/internal/platform/outbound"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
)

// Client defaults.
const (
	// DefaultTimeout bounds each Crowd call when Client.Timeout is zero [I]:
	// long enough for a loaded Crowd, short enough that a login waiting on
	// an unreachable one is refused rather than left hanging.
	DefaultTimeout = 10 * time.Second
	// maxBody bounds every answer read [I]; a Crowd answer is a few
	// kilobytes, a page of 1,000 group names well under it.
	maxBody = 1 << 20
	// pageSize is the max-results of each nested group page, Crowd's own
	// default page size.
	pageSize = 1000
	// restBase is Crowd's usermanagement REST resource, under server_url.
	restBase = "/rest/usermanagement/1/"
)

// Client is the Crowd REST client (owner decision 9: our own net/http
// client, no Crowd library). It implements crowd.Server over one
// outbound.Client per settings revision: Crowd's URL and proxy choice change
// at run time, so a new revision builds a new client and closes the last.
// Use it by pointer; its zero value but Revocation is production's.
type Client struct {
	// Revocation is the runtime's certificate revocation set.
	Revocation *revocation.Set
	// RootCAs verifies an https server_url; nil is the system pool.
	RootCAs *x509.CertPool
	// Timeout bounds each call; zero means DefaultTimeout.
	Timeout time.Duration
	// Lookup resolves host names; nil is the system resolver.
	Lookup func(context.Context, string) ([]net.IPAddr, error)
	// EnvProxy is the proxy use_default_proxy means, "the proxy from the
	// environment" (idtoken.UseProxy's meaning); nil is
	// http.ProxyFromEnvironment.
	EnvProxy func(*http.Request) (*url.URL, error)
	// Log receives the one warning a refused application password raises;
	// nil means slog.Default().
	Log *slog.Logger

	mu       sync.Mutex
	revision string
	current  *outbound.Client
	base     url.URL
}

var _ crowd.Server = (*Client)(nil)

func (c *Client) timeout() time.Duration {
	if c.Timeout <= 0 {
		return DefaultTimeout
	}
	return c.Timeout
}

func (c *Client) log() *slog.Logger {
	if c.Log == nil {
		return slog.Default()
	}
	return c.Log
}

func unavailable(op, reason string) error { return &crowd.ServerError{Op: op, Reason: reason} }

// client is the outbound client of snap's revision, built on first use.
func (c *Client) client(snap crowd.Snapshot) (*outbound.Client, url.URL, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.current != nil && c.revision == snap.Revision {
		return c.current, c.base, nil
	}
	next, base, err := c.build(snap)
	if err != nil {
		return nil, url.URL{}, err
	}
	if c.current != nil {
		c.current.Close()
	}
	c.current, c.revision, c.base = next, snap.Revision, base
	return next, base, nil
}

// build is the client of one revision. The configured origin is granted as
// a private address, so a Crowd on a private network or loopback can be
// dialled, the trust LDAP gives its configured URL [I]; so is the proxy's,
// which the administrator also chose. No other private address is granted,
// and a redirect is never followed.
func (c *Client) build(snap crowd.Snapshot) (*outbound.Client, url.URL, error) {
	u, err := url.Parse(snap.Settings.ServerURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, url.URL{}, unavailable("configure", "server_url is not an http or https URL")
	}
	base := url.URL{Scheme: u.Scheme, Host: u.Host}
	grants := []string{outbound.Origin(&base)}
	var proxy *url.URL
	if snap.Settings.UseDefaultProxy {
		env := c.EnvProxy
		if env == nil {
			env = http.ProxyFromEnvironment
		}
		if proxy, err = env(&http.Request{URL: &base}); err != nil {
			return nil, url.URL{}, unavailable("configure", "the environment's proxy is not a URL")
		}
		if proxy != nil {
			grants = append(grants, outbound.Origin(proxy))
		}
	}
	policy, err := outbound.NewPolicy(grants, c.Lookup)
	if err != nil {
		return nil, url.URL{}, unavailable("configure", "server_url or the proxy is not a valid origin")
	}
	client, err := outbound.NewClient(outbound.ClientOptions{
		Revocation: c.Revocation, Family: "crowd", Base: &base, Proxy: proxy, Policy: policy,
		RootCAs: c.RootCAs, SocketTimeout: c.timeout(), NoRedirects: true,
	})
	if err != nil {
		return nil, url.URL{}, unavailable("configure", "server_url or the proxy is not usable")
	}
	base.Path = strings.TrimSuffix(u.Path, "/") + restBase
	return client, base, nil
}

// call sends one request and returns the status and the bounded body. A
// transport failure, a 401 and a 5xx are a *crowd.ServerError; every other
// status is the caller's to map.
func (c *Client) call(
	ctx context.Context,
	snap crowd.Snapshot,
	op, method, endpoint string,
	query url.Values,
	body any,
) (int, []byte, error) {
	client, base, err := c.client(snap)
	if err != nil {
		return 0, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()
	target := base
	target.Path += endpoint
	target.RawQuery = query.Encode()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, unavailable(op, "encode the request")
		}
		reader = bytes.NewReader(b)
	}
	//nolint:gosec // G704: the administrator's server_url; the outbound client dials only its granted origin.
	req, err := http.NewRequestWithContext(ctx, method, target.String(), reader)
	if err != nil {
		return 0, nil, unavailable(op, "build the request")
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.SetBasicAuth(snap.Settings.ApplicationName, snap.Password)
	resp, err := client.Do(req)
	if err != nil {
		// outbound's errors name no endpoint; the request URL may hold a
		// token, so it is never part of the error.
		return 0, nil, unavailable(op, outbound.SafeError(err).Error())
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	switch {
	case err != nil:
		return 0, nil, unavailable(op, "read the answer: "+outbound.SafeError(err).Error())
	case len(data) > maxBody:
		return 0, nil, unavailable(op, "the answer is larger than 1 MiB")
	case resp.StatusCode == http.StatusUnauthorized:
		// Crowd refused the application itself: a configuration mistake,
		// never a wrong user password, so nobody is locked out over it.
		c.log().WarnContext(ctx, "Crowd refused the application name or password; check the Crowd settings",
			"host", base.Hostname(), "operation", op)
		return 0, nil, unavailable(op, "Crowd refused the application credentials")
	case resp.StatusCode >= http.StatusInternalServerError:
		return 0, nil, unavailable(op, "Crowd answered "+strconv.Itoa(resp.StatusCode))
	}
	return resp.StatusCode, data, nil
}

// decode reads a 200's JSON entity, anything else being unavailable but
// the refusals the caller listed.
func decode(op string, status int, data []byte, v any, refusals ...int) error {
	for _, r := range refusals {
		if status == r {
			return crowd.ErrRefused
		}
	}
	if status != http.StatusOK && status != http.StatusCreated {
		return unavailable(op, "Crowd answered "+strconv.Itoa(status))
	}
	if v == nil {
		return nil
	}
	if err := json.Unmarshal(data, v); err != nil {
		return unavailable(op, "the answer is not Crowd's JSON")
	}
	return nil
}

// userEntity is Crowd's user JSON.
type userEntity struct {
	Name        string `json:"name"`
	Email       string `json:"email"`
	DisplayName string `json:"display-name"` //nolint:tagliatelle // Crowd's wire name
	Active      bool   `json:"active"`
}

func (u userEntity) user() crowd.User {
	return crowd.User{Name: u.Name, Email: u.Email, DisplayName: u.DisplayName, Active: u.Active}
}

// sessionEntity is Crowd's session JSON, of which only the user is read.
type sessionEntity struct {
	User struct {
		Name string `json:"name"`
	} `json:"user"`
}

type validationFactor struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Authenticate implements crowd.Server. A 400 of any reason refuses, and
// so does a user Crowd answers as inactive.
func (c *Client) Authenticate(ctx context.Context, snap crowd.Snapshot, name, password string) (crowd.User, error) {
	const op = "authenticate"
	status, data, err := c.call(ctx, snap, op, http.MethodPost, "authentication", url.Values{"username": {name}},
		map[string]string{"value": password})
	if err != nil {
		return crowd.User{}, err
	}
	var u userEntity
	if err := decode(op, status, data, &u, http.StatusBadRequest); err != nil {
		return crowd.User{}, err
	}
	if !u.Active {
		return crowd.User{}, crowd.ErrRefused
	}
	return u.user(), nil
}

// ValidateSession implements crowd.Server, sending remote_address as the
// only validation factor. A 400 (wrong factors) or a 404 (unknown or
// expired token) refuses.
func (c *Client) ValidateSession(ctx context.Context, snap crowd.Snapshot, token, remoteAddr string) error {
	const op = "validate session"
	status, data, err := c.call(ctx, snap, op, http.MethodPost, "session/"+url.PathEscape(token), nil,
		map[string][]validationFactor{"validationFactors": {{Name: "remote_address", Value: remoteAddr}}})
	if err != nil {
		return err
	}
	return decode(op, status, data, nil, http.StatusBadRequest, http.StatusNotFound)
}

// SessionUser implements crowd.Server; a 404 refuses.
func (c *Client) SessionUser(ctx context.Context, snap crowd.Snapshot, token string) (string, error) {
	const op = "read session"
	status, data, err := c.call(ctx, snap, op, http.MethodGet, "session/"+url.PathEscape(token), nil, nil)
	if err != nil {
		return "", err
	}
	var s sessionEntity
	if err := decode(op, status, data, &s, http.StatusBadRequest, http.StatusNotFound); err != nil {
		return "", err
	}
	if s.User.Name == "" {
		return "", unavailable(op, "the session names no user")
	}
	return s.User.Name, nil
}

// User implements crowd.Server; a 404 refuses.
func (c *Client) User(ctx context.Context, snap crowd.Snapshot, name string) (crowd.User, error) {
	const op = "read user"
	status, data, err := c.call(ctx, snap, op, http.MethodGet, "user", url.Values{"username": {name}}, nil)
	if err != nil {
		return crowd.User{}, err
	}
	var u userEntity
	if err := decode(op, status, data, &u, http.StatusBadRequest, http.StatusNotFound); err != nil {
		return crowd.User{}, err
	}
	return u.user(), nil
}

// Groups implements crowd.Server, a page of pageSize at a time. A user with
// more than crowd.MaxGroups groups is an error, not a partial list.
func (c *Client) Groups(ctx context.Context, snap crowd.Snapshot, name string) ([]string, error) {
	const op = "read groups"
	var out []string
	for start := 0; ; start += pageSize {
		status, data, err := c.call(ctx, snap, op, http.MethodGet, "user/group/nested", url.Values{
			"username": {name}, "start-index": {strconv.Itoa(start)}, "max-results": {strconv.Itoa(pageSize)},
		}, nil)
		if err != nil {
			return nil, err
		}
		var page struct {
			Groups []struct {
				Name string `json:"name"`
			} `json:"groups"`
		}
		if err := decode(op, status, data, &page, http.StatusBadRequest, http.StatusNotFound); err != nil {
			if errors.Is(err, crowd.ErrRefused) {
				return nil, unavailable(op, "Crowd does not know the user it accepted")
			}
			return nil, err
		}
		for _, g := range page.Groups {
			out = append(out, g.Name)
		}
		if len(out) > crowd.MaxGroups {
			return nil, unavailable(op, fmt.Sprintf("the user has more than %d groups", crowd.MaxGroups))
		}
		if len(page.Groups) < pageSize {
			return out, nil
		}
	}
}

// InvalidateSession implements crowd.Server: 204, or 404 for a session that
// is gone already, both of which leave no Crowd session.
func (c *Client) InvalidateSession(ctx context.Context, snap crowd.Snapshot, token string) error {
	const op = "end session"
	status, _, err := c.call(ctx, snap, op, http.MethodDelete, "session/"+url.PathEscape(token), nil, nil)
	if err != nil {
		return err
	}
	if status != http.StatusNoContent && status != http.StatusOK && status != http.StatusNotFound {
		return unavailable(op, "Crowd answered "+strconv.Itoa(status))
	}
	return nil
}

// CookieConfig implements crowd.Server.
func (c *Client) CookieConfig(ctx context.Context, snap crowd.Snapshot) (crowd.CookieConfig, error) {
	const op = "read cookie configuration"
	status, data, err := c.call(ctx, snap, op, http.MethodGet, "config/cookie", nil, nil)
	if err != nil {
		return crowd.CookieConfig{}, err
	}
	var cc struct {
		Name   string `json:"name"`
		Domain string `json:"domain"`
		Secure bool   `json:"secure"`
	}
	if err := decode(op, status, data, &cc); err != nil {
		return crowd.CookieConfig{}, err
	}
	return crowd.CookieConfig{Name: cc.Name, Domain: cc.Domain, Secure: cc.Secure}, nil
}
