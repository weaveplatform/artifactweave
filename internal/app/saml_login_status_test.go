package app

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access"
	samlsignin "github.com/weaveplatform/artifactweave/internal/access/adapters/saml"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
)

const (
	samlLoginACS       = "POST " + samlsignin.ACSPattern
	samlLoginLegacyACS = "POST " + samlsignin.LegacyACSPattern
	samlLoginMetadata  = "GET " + samlsignin.MetadataPattern
)

// samlLoginStatusRows cover the SAML sign-in callbacks (#2632, SAML-02), as
// a browser without credentials calls them. Signed assertions, refusals of
// forged ones and the sign-in itself are in internal/access/adapters/saml
// and test/server/access/saml_login_test.go; these rows inventory each
// answer the routes give before package saml verifies anything.
func samlLoginStatusRows() []statusCase {
	acs := strings.TrimSuffix(samlsignin.ACSPattern, "{name}")
	metadata := strings.TrimSuffix(samlsignin.MetadataPattern, "{name}")
	// A Response that names its issuer and answers no request this process
	// made, as a stale browser tab posts one.
	unsolicited := url.Values{
		"SAMLResponse": {base64.StdEncoding.EncodeToString([]byte(
			`<samlp:Response xmlns:samlp="urn:oasis:names:tc:SAML:2.0:protocol" ` +
				`xmlns:saml="urn:oasis:names:tc:SAML:2.0:assertion" ID="_r" Version="2.0">` +
				`<saml:Issuer>https://idp.example/entity</saml:Issuer></samlp:Response>`))},
		"RelayState": {"never-issued"},
	}.Encode()
	return []statusCase{
		{samlLoginMetadata, metadata + "status", "", "", 200},
		{samlLoginMetadata, metadata + "absent", "", "", 404},
		{samlLoginMetadata, metadata + "status-off", "", "", 404},
		{samlLoginACS, acs + "absent", "", "form:SAMLResponse=x", 404},
		{samlLoginACS, acs + "status-off", "", "form:SAMLResponse=x", 404},
		{samlLoginACS, acs + "status", "", "form:RelayState=x", 400},
		{samlLoginACS, acs + "status", "", "form:SAMLResponse=bm90LXhtbA", 400},
		{samlLoginACS, acs + "status", "", "form:" + unsolicited, 303},
		{samlLoginACS, acs + "status", "", "form:SAMLResponse=" + strings.Repeat("A", samlsignin.MaxResponse), 413},
		// The legacy ACS's 307 needs a sign-in this process started, which
		// TestUnitSAMLLoginLegacyACS and TestAccSAMLLoginLegacyACS make.
		{samlLoginLegacyACS, samlsignin.LegacyACSPattern, "", "form:RelayState=x", 400},
		{samlLoginLegacyACS, samlsignin.LegacyACSPattern, "", "form:" + unsolicited, 303},
		{samlLoginLegacyACS, samlsignin.LegacyACSPattern, "", "form:SAMLResponse=" + strings.Repeat("A", samlsignin.MaxResponse), 413},
	}
}

// seedSAMLLogin stores an enabled setting, status, and a disabled one,
// status-off.
func seedSAMLLogin(t *testing.T, db *inmem.Store, _ blob.Store) {
	t.Helper()
	svc := access.SAMLServiceOf(db)
	off := false
	for name, enabled := range map[string]*bool{"status": nil, "status-off": &off} {
		ch := accessapi.SAMLChange{
			Name: name, LoginURL: ptr("https://idp.example/sso"), LogoutURL: ptr("https://idp.example/slo"),
			Certificate: ptr(samlTestCertificate), ServiceProviderName: ptr("https://idp.example/entity"),
			EnableIntegration: enabled,
		}
		if err := db.Tx(t.Context(), func(ctx context.Context) error {
			_, err := svc.Create(ctx, ch)
			return err //nolint:wrapcheck // the test's own
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// tuneSAMLLogin mounts the SAML adapter over the fixture's store, under the
// native login origin nativeStatusTune sets.
func tuneSAMLLogin(c *RouterConfig) {
	nativeStatusTune(c)
	c.SignInAdapters = append(c.SignInAdapters, samlsignin.New(samlsignin.Deps{
		Settings: access.SAMLServiceOf(c.Store.(*inmem.Store)), Origin: c.NativeLoginOrigin, NativeLogin: true,
	}))
}

var samlLoginStatusPart = statusPart{
	handwritten: map[string]bool{samlLoginACS: true, samlLoginLegacyACS: true, samlLoginMetadata: true},
	rows:        samlLoginStatusRows, seed: seedSAMLLogin, tune: tuneSAMLLogin,
}

// samlLoginMatrixPart holds the callbacks to every principal: all are
// public, so whatever credentials a caller sends, the answer is the one a
// browser without them gets.
var samlLoginMatrixPart = matrixPart{
	rows: func() []matrixRow {
		var out []matrixRow
		for _, c := range samlLoginStatusRows() {
			if c.expected == 200 || c.expected == 400 || c.expected == 303 {
				out = append(out, matrixRow{route: c.route, path: c.path, body: c.body, who: noCredentials, ok: c.expected, open: true})
			}
		}
		return out
	},
	seed: func(t *testing.T, f *matrixFixture) { seedSAMLLogin(t, f.db, nil) }, tune: tuneSAMLLogin,
}

// TestAccSAMLLoginLegacyACSHead: the legacy ACS is POST-only, as 7.x's
// @POST resource is. Its POST is public; a HEAD is not a callback, so
// authentication answers it first, and an authenticated HEAD gets 405
// rather than the repository handlers' 404. It has no GET whose HEAD
// handwrittenHeads could decide.
func TestAccSAMLLoginLegacyACSHead(t *testing.T) {
	h := statusFixture(t, false)
	for _, tc := range []struct {
		method, body string
		creds        map[string]string
		want         int
	}{
		{http.MethodHead, "", nil, http.StatusUnauthorized},
		{http.MethodHead, "", basic("admin", "pw"), http.StatusMethodNotAllowed},
		{http.MethodPost, "RelayState=x", nil, http.StatusBadRequest},
	} {
		r := httptest.NewRequestWithContext(t.Context(), tc.method, samlsignin.LegacyACSPattern, strings.NewReader(tc.body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for k, v := range tc.creds {
			r.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != tc.want || (rec.Code == http.StatusMethodNotAllowed && rec.Header().Get("Allow") != http.MethodPost) {
			t.Errorf("%s %s as %v: %d %v, want %d", tc.method, samlsignin.LegacyACSPattern, tc.creds != nil, rec.Code, rec.Header(), tc.want)
		}
	}
}
