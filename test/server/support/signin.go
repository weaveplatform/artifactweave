package support

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// LegacyTokenRoute is the token route that takes a password: the Access API
// takes none, so a suite that knows only a password starts here, as jf c add
// does.
const LegacyTokenRoute = "/artifactory/api/security/token"

// SignIn makes the in-process request r to h one the Access API takes: where
// r sends a password to a route under /access, it swaps the password for a
// token at LegacyTokenRoute and sends that instead, as jf does. So suites name
// one user and password for every route. DoWithBody calls it; a test that
// builds its own request calls it once the credentials are set.
//
// Every other request stays as it is, and so does one whose password h gives
// no token for: its refusal then shows in r's own answer. POST
// /access/api/v1/tokens keeps its password too, because
// token.allow_basic_auth decides about that one. A test of the refusal itself
// must not use SignIn.
func SignIn(h http.Handler, r *http.Request) {
	signIn(r, func(mint *http.Request) (int, []byte) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, mint)
		return rec.Code, rec.Body.Bytes()
	})
}

// SignInOver is SignIn for a request that c will send over the network. A
// failure to reach the server leaves r as it is, so sending r reports it.
func SignInOver(c *http.Client, r *http.Request) {
	signIn(r, func(mint *http.Request) (int, []byte) {
		mint.RequestURI = ""
		resp, err := c.Do(mint)
		if err != nil {
			return 0, nil
		}
		defer resp.Body.Close() //nolint:errcheck // a short body fails to decode below
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return 0, nil
		}
		return resp.StatusCode, body
	})
}

func signIn(r *http.Request, send func(*http.Request) (int, []byte)) {
	user, password, ok := r.BasicAuth()
	if !ok || !strings.HasPrefix(r.URL.Path, "/access/") || accessapi.LooksLikeToken(password) ||
		r.Method == http.MethodPost && r.URL.Path == "/access/api/v1/tokens" {
		return
	}
	target := url.URL{Scheme: r.URL.Scheme, Host: r.URL.Host, Path: LegacyTokenRoute}
	// Within Access's revocable threshold, so the token is in no list and no
	// revocation of the test's. A test that cancels r still gets its token.
	form := url.Values{"username": {user}, "expires_in": {"600"}}
	mint := httptest.NewRequestWithContext(context.WithoutCancel(r.Context()), http.MethodPost, target.String(),
		strings.NewReader(form.Encode()))
	mint.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mint.SetBasicAuth(user, password)
	status, body := send(mint)
	var issued struct {
		AccessToken string `json:"access_token"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &issued) != nil || issued.AccessToken == "" {
		return
	}
	r.Header.Set("Authorization", "Bearer "+issued.AccessToken)
}

// IdentityStore is what Authenticator needs of a suite's store: the users, and
// the instance identity and keys behind the tokens.
type IdentityStore interface {
	SeedStore
	token.Store
}

// Authenticator returns o's authenticator over db, at the tests' cheap hash,
// and the token service it verifies tokens with. A router needs both for its
// Access API, which takes no password: SignIn swaps the suite's for a token.
// It creates db's instance identity when there is none.
func Authenticator(t *testing.T, db IdentityStore, o authn.Options) (*authn.Authenticator, *token.Service) {
	t.Helper()
	if err := instance.EnsureInstance(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	tokens, err := token.New(t.Context(), db, token.Options{KeyBits: 1024})
	if err != nil {
		t.Fatal(err)
	}
	o.Hash, o.Tokens = TestHash, tokens
	a, err := authn.NewAuthenticator(db.Users(), db.Settings(), o)
	if err != nil {
		t.Fatal(err)
	}
	return a, tokens
}
