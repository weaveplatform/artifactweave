package acceptance

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/cucumber/godog"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/adapters/oidcidp"
)

// nativeOAuth is an OpenID Connect provider the registry signs in through
// (OAUTH-02): QUA-01's in-process issuer, whose CA the server trusts through
// SSL_CERT_FILE and the approval browser through its own pool.
type nativeOAuth struct {
	issuer *accesstest.Issuer
}

const (
	nativeOAuthClient = "artifactweave-native"
	nativeOAuthSecret = "native-oauth-client-secret-fixture"
)

func (w *world) registerNativeLoginOAuth(sc *godog.ScenarioContext) {
	sc.Step(`^the registry supports native browser approval through OpenID Connect sign-in$`, func() error { return w.startNativeLoginOAuth(true) })
	sc.Step(`^the registry supports native browser approval through OpenID Connect sign-in without stored users$`, func() error { return w.startNativeLoginOAuth(false) })
	sc.Step(`^an OpenID Connect sign-in is refused native approval with a message$`, w.nativeOAuthTransientRefused)
}

// startNativeLoginOAuth starts the native-login registry with an openId
// provider named corp at the issuer. The administrator writes the internal
// password switch on first, so the fixture's Basic requests keep working
// after the provider's enabled write (which defaults an unwritten switch
// off).
func (w *world) startNativeLoginOAuth(persist bool) error {
	is := accesstest.StartIssuer(w.t)
	dir := w.t.TempDir()
	caFile := filepath.Join(dir, "oauth-ca.pem")
	if err := os.WriteFile(caFile, is.Primary.CAPEM(), 0o600); err != nil {
		return err
	}
	w.env = append(w.env, "SSL_CERT_FILE="+caFile)
	if err := w.startNativeLoginMode(true); err != nil {
		return err
	}
	f := w.nativeLogin
	f.oauth = &nativeOAuth{issuer: is}
	transport := f.client.Transport.(*http.Transport).Clone()
	pool := x509.NewCertPool()
	pool.AddCert(f.front.Certificate())
	if !pool.AppendCertsFromPEM(is.Primary.CAPEM()) {
		return fmt.Errorf("issuer CA")
	}
	transport.TLSClientConfig = transport.TLSClientConfig.Clone()
	transport.TLSClientConfig.RootCAs = pool
	f.client.Transport = transport
	is.Primary.Client(nativeOAuthClient, nativeOAuthSecret, f.front.URL+oidcidp.CallbackPath)
	if err := w.backendRequest("PUT", "/access/api/v1/config/security/authentication/basic_authentication_enabled", `{"enabled":true}`, 200); err != nil {
		return err
	}
	doc := fmt.Sprintf("security:\n  oauthSettings:\n    enableIntegration: true\n    persistUsers: %t\n"+
		"    oauthProvidersSettings:\n      corp:\n        enabled: true\n        providerType: openId\n"+
		"        id: %s\n        secret: %s\n        authUrl: %[4]s/authorize\n        tokenUrl: %[4]s/token\n        apiUrl: %[4]s/userinfo\n",
		persist, nativeOAuthClient, nativeOAuthSecret, is.Primary.URL())
	w.next = map[string]string{"Content-Type": "application/yaml"}
	return w.backendRequest("PATCH", "/artifactory/api/system/configuration", doc, 200)
}

// signIn chooses corp on the approval page at loginURL and follows the
// issuer back through the callback and the completion page, returning the
// consent page the completion answers and its CSRF token.
func (o *nativeOAuth) signIn(ctx context.Context, f *nativeLoginFixture, loginURL, user string) (*http.Response, consentForm, error) {
	o.issuer.Primary.Queue(accesstest.Identity{Subject: "sub-" + user, Claims: map[string]any{
		"preferred_username": user, "email": user + "@example.test", "email_verified": true,
	}})
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, loginURL, nil)
	if err != nil {
		return nil, consentForm{}, err
	}
	resp, err := f.client.Do(r)
	if err != nil {
		return nil, consentForm{}, err
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16384))
	_ = resp.Body.Close()
	if err != nil {
		return nil, consentForm{}, err
	}
	match := approvalCSRF.FindSubmatch(body)
	if resp.StatusCode != 200 || len(match) != 2 || !strings.Contains(string(body), "Sign in with corp") {
		return nil, consentForm{}, fmt.Errorf("approval page status=%d without the corp provider", resp.StatusCode)
	}
	choice := url.Values{"action": {"sso"}, "provider": {"oauth:corp"}, "csrf": {string(match[1])}}
	r, err = http.NewRequestWithContext(ctx, http.MethodPost, resp.Request.URL.String(), strings.NewReader(choice.Encode()))
	if err != nil {
		return nil, consentForm{}, err
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", f.front.URL)
	// The client follows the issuer's redirect to the callback and the
	// callback's to the completion page.
	resp, err = f.client.Do(r)
	if err != nil {
		return nil, consentForm{}, err
	}
	page, err := io.ReadAll(io.LimitReader(resp.Body, 16384))
	_ = resp.Body.Close()
	if err != nil {
		return nil, consentForm{}, err
	}
	resp.Body = io.NopCloser(strings.NewReader(string(page)))
	if requests := o.issuer.Primary.Requests(); len(requests) == 0 || requests[len(requests)-1].CodeChallengeMethod != "S256" {
		return nil, consentForm{}, fmt.Errorf("the issuer saw no S256 authorization")
	}
	if !strings.HasPrefix(resp.Request.URL.Path, "/ui/native-login/sso/complete") {
		return nil, consentForm{}, fmt.Errorf("sign-in ended at %s status=%d", resp.Request.URL.Path, resp.StatusCode)
	}
	var form consentForm
	if m := approvalCSRF.FindSubmatch(page); len(m) == 2 {
		form.csrf = string(m[1])
	}
	if m := approvalAction.FindSubmatch(page); len(m) == 2 {
		form.action = html.UnescapeString(string(m[1]))
	}
	return resp, form, nil
}

// consentForm is the consent page's form: its CSRF token and the absolute
// path it posts to.
type consentForm struct{ csrf, action string }

var approvalAction = regexp.MustCompile(`<form method="post" action="([^"]+)">`)

// approve posts the consent form's approve action.
func (c consentForm) approve(ctx context.Context, f *nativeLoginFixture) (*http.Response, error) {
	values := url.Values{"action": {"approve"}, "csrf": {c.csrf}}
	target, err := url.Parse(f.front.URL)
	if err != nil {
		return nil, err
	}
	action, err := target.Parse(c.action)
	if err != nil {
		return nil, err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, action.String(), strings.NewReader(values.Encode()))
	if err != nil {
		return nil, err
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", f.front.URL)
	return f.client.Do(r)
}

// approveOAuth is approve's sign-in through corp as native-user.
func (f *nativeLoginFixture) approveOAuth(ctx context.Context, loginURL string) error {
	resp, form, err := f.oauth.signIn(ctx, f, loginURL, "native-user")
	if err != nil {
		return err
	}
	page, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || form.csrf == "" || form.action == "" || !strings.Contains(string(page), "Signed in as native-user via corp") {
		return fmt.Errorf("completion status=%d without the OAuth session", resp.StatusCode)
	}
	approved, err := form.approve(ctx, f)
	if err != nil {
		return err
	}
	defer approved.Body.Close()
	if approved.StatusCode == 303 && f.callback != nil {
		return f.callback(ctx, approved.Header.Get("Location"))
	}
	if approved.StatusCode != 200 {
		return fmt.Errorf("OAuth approval status=%d", approved.StatusCode)
	}
	return nil
}

// nativeOAuthTransientRefused starts an npm web login over the wire,
// signs in through a provider whose users are not stored, and sees ID-03's
// message where a consent would be; the poll never yields a token.
func (w *world) nativeOAuthTransientRefused() error {
	f := w.nativeLogin
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, f.front.URL+"/artifactory/api/npm/native-login/-/v1/login", strings.NewReader(`{}`))
	if err != nil {
		return err
	}
	r.Header.Set("Content-Type", "application/json")
	resp, err := f.client.Do(r)
	if err != nil {
		return err
	}
	var urls nativeURLs
	err = json.NewDecoder(resp.Body).Decode(&urls)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != 200 {
		return fmt.Errorf("npm web login start status=%d: %v", resp.StatusCode, err)
	}
	page, form, err := f.oauth.signIn(ctx, f, urls.LoginURL, "transient-user")
	if err != nil {
		return err
	}
	body, _ := io.ReadAll(page.Body)
	refused := page.StatusCode == 400 && strings.Contains(string(body), "not stored in artifactweave")
	if !refused {
		if page.StatusCode != 200 || form.csrf == "" || form.action == "" {
			return fmt.Errorf("transient completion status=%d", page.StatusCode)
		}
		approved, err := form.approve(ctx, f)
		if err != nil {
			return err
		}
		answer, _ := io.ReadAll(approved.Body)
		_ = approved.Body.Close()
		if approved.StatusCode != 400 || !strings.Contains(string(answer), "not stored in artifactweave") {
			return fmt.Errorf("transient approval status=%d without the refusal message", approved.StatusCode)
		}
	}
	r, err = http.NewRequestWithContext(ctx, http.MethodGet, urls.DoneURL, nil)
	if err != nil {
		return err
	}
	done, err := f.client.Do(r)
	if err != nil {
		return err
	}
	_ = done.Body.Close()
	if done.StatusCode == 200 {
		return fmt.Errorf("a transient OAuth user's login yielded a token")
	}
	return nil
}
