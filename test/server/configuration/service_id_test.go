package configuration_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

const serviceIDPath = "/artifactory/api/system/service_id"

// serviceIDHandler serves a store whose instance id differs from the other
// fixtures', so a body that matched them by accident would fail here.
func serviceIDHandler(t *testing.T) (http.Handler, *token.Service) {
	t.Helper()
	ctx := context.Background()
	db := inmem.New()
	cheapSeed(t, db)
	if err := db.Users().Create(ctx, accesstest.User{Name: "user", PasswordHash: cheapHash}); err != nil {
		t.Fatal(err)
	}
	if err := db.Instance().Init(ctx, instance.InstanceIdentity{
		InstanceID: "jfrt@0f1e2d3c-4b5a-4687-9a0b-1c2d3e4f5a6b", ProtocolVersion: 1,
	}); err != nil {
		t.Fatal(err)
	}
	tokens, err := token.New(ctx, db, token.Options{KeyBits: 1024})
	if err != nil {
		t.Fatal(err)
	}
	a, err := authn.NewAuthenticator(db.Users(), db.Settings(), authn.Options{
		Hash: testHash, Tokens: tokens,
	})
	if err != nil {
		t.Fatal(err)
	}
	return New(Config{
		CompatVersion: "7.155.0", Store: db, Auth: a, Tokens: tokens, PasswordHash: testHash,
	}), tokens
}

// TestAccServiceID: an administrator, a user without a right and a caller
// without credentials, with anonymous access off, read the stored
// instance id as bare text and nothing else, the id whose UUID the token
// issuer carries after jfac@, as captured on JFrog 7.184.0. Credentials that
// are wrong are still refused, and the licence beside it stays with
// administrators.
func TestAccServiceID(t *testing.T) {
	h, tokens := serviceIDHandler(t)
	const (
		want        = "jfrt@0f1e2d3c-4b5a-4687-9a0b-1c2d3e4f5a6b"
		licencePath = "/artifactory/api/system/license"
	)
	// Nothing turns anonymous access on here, so it is off.
	for name, c := range map[string]struct {
		as      map[string]string
		licence int
	}{
		"administrator":  {basic("admin", "pw"), http.StatusOK},
		"user":           {basic("user", "pw"), http.StatusForbidden},
		"no credentials": {nil, http.StatusUnauthorized},
	} {
		rec := do(t, h, http.MethodGet, serviceIDPath, c.as, "")
		if rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Errorf("%s: %d %q, want 200 %q", name, rec.Code, rec.Body, want)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/plain" {
			t.Errorf("%s: Content-Type %q, want text/plain", name, ct)
		}
		if rec := do(t, h, http.MethodGet, licencePath, c.as, ""); rec.Code != c.licence {
			t.Errorf("%s: licence %d, want %d: %s", name, rec.Code, c.licence, rec.Body)
		}
	}
	if rec := do(t, h, http.MethodGet, serviceIDPath, basic("admin", "wrong"), ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("a wrong password: %d %s, want 401", rec.Code, rec.Body)
	}
	if got := "jfac@" + strings.TrimPrefix(want, "jfrt@"); got != tokens.Issuer() {
		t.Errorf("issuer %q, want %q", tokens.Issuer(), got)
	}
}

// TestAccServiceIDGrantAdmin follows jf rt atc --grant-admin: read the service
// id, ask the legacy token API for the scope <id>:admin, and use the token
// as an administrator.
func TestAccServiceIDGrantAdmin(t *testing.T) {
	h, _ := serviceIDHandler(t)
	id := do(t, h, http.MethodGet, serviceIDPath, basic("admin", "pw"), "").Body.String()
	rec := do(
		t,
		h,
		http.MethodPost,
		"/artifactory/api/security/token",
		formAs(basic("admin", "pw")),
		url.Values{
			"username":   {"admin"},
			"scope":      {id + ":admin"},
			"expires_in": {"3600"},
		}.Encode(),
	)
	created := decodeObject(t, rec.Body.String())
	if rec.Code != http.StatusOK || created["scope"] != "applied-permissions/admin" {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	access, _ := created["access_token"].(string)
	rec = do(t, h, http.MethodGet, serviceIDPath, bearerAuth(access), "")
	if rec.Code != http.StatusOK || rec.Body.String() != id {
		t.Fatalf("service id with the granted token: %d %s", rec.Code, rec.Body)
	}
}
