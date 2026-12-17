package access_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// asClone turns the fixture's instance into a clone of itself, as
// `artifactweave instance clone` does, before the router is built: the
// seeded tokens keep the subjects of the original's issuer.
func asClone(t *testing.T) func(*Config) {
	return func(c *Config) {
		ctx := t.Context()
		old, err := c.Store.Instance().Get(ctx)
		if err != nil {
			t.Fatal(err)
		}
		next, err := instance.NewClone(old, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Store.Instance().Update(ctx, next); err != nil {
			t.Fatal(err)
		}
		if c.Tokens, err = token.New(ctx, c.Store, token.Options{KeyBits: 1024}); err != nil {
			t.Fatal(err)
		}
		c.Auth, err = authn.NewAuthenticator(c.Store.Users(), c.Store.Settings(), authn.Options{
			Hash: testHash, Tokens: c.Tokens, APIRestrictions: c.Store.APIRestrictions(),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestAccCloneOwnerKeepsTokens: on a clone a user still lists and revokes
// the tokens issued to them before the backup, whose subjects name the
// original's issuer (CLONE-01), and still cannot touch another user's.
func TestAccCloneOwnerKeepsTokens(t *testing.T) {
	h := tokenFixture(t, asClone(t))
	user := basic("user", "pw")
	rec := do(t, h, http.MethodGet, "/access/api/v1/tokens", user, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"user-token"`) ||
		strings.Contains(rec.Body.String(), `"admin-token"`) {
		t.Fatalf("user's list on the clone: %d %s", rec.Code, rec.Body)
	}
	mustStatus(t, do(t, h, http.MethodGet, "/access/api/v1/tokens/user-token", user, ""), http.StatusOK,
		"the user's own pre-clone token")
	mustStatus(t, do(t, h, http.MethodGet, "/access/api/v1/tokens/admin-token", user, ""), http.StatusForbidden,
		"another user's token")
	mustStatus(t, do(t, h, http.MethodDelete, "/access/api/v1/tokens/user-token", user, ""), http.StatusOK,
		"the user's revoke of their own pre-clone token")
	mustStatus(t, do(t, h, http.MethodGet, "/access/api/v1/tokens/user-token", basic("admin", "pw"), ""), http.StatusNotFound,
		"the token after its revoke")
}
