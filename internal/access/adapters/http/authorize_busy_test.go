package accesshttp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

// failingAuthorizer fails every evaluation with err.
type failingAuthorizer struct {
	accessapi.Authorizer
	err error
}

func (a failingAuthorizer) Authorize(
	context.Context, kernel.Principal, bool,
) (kernel.Principal, accessapi.Decider, error) {
	return kernel.Principal{}, nil, a.err
}

// TestAccAuthenticateBusyStore: a permission evaluation that a busy store
// refused answers 503 with Retry-After, for a verified caller and for
// anonymous, as admission's own storage failures do; any other failure stays
// a 500 without one, and neither answer names the store's error.
func TestAccAuthenticateBusyStore(t *testing.T) {
	db := inmem.New()
	cheapSeed(t, db)
	if err := db.Settings().Put(t.Context(), settings.SettingAnonymousAccess, true); err != nil {
		t.Fatal(err)
	}
	a, err := authn.NewAuthenticator(db.Users(), db.Settings(), authn.Options{Hash: testHash})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name       string
		err        error
		status     int
		retryAfter string
	}{
		{"busy", fmt.Errorf("sqlite: %w: driver detail", kernel.ErrStoreBusy), http.StatusServiceUnavailable, "1"},
		{"other", errors.New("driver detail"), http.StatusInternalServerError, ""},
	} {
		for caller, headers := range map[string]map[string]string{"verified": basic("admin", "pw"), "anonymous": nil} {
			t.Run(c.name+"/"+caller, func(t *testing.T) {
				o := testAuthnOptions(a, db)
				o.Authorizer = failingAuthorizer{err: c.err}
				h := Authenticate(o)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
					t.Error("the request reached the handler")
				}))
				rec := do(t, h, http.MethodGet, "/artifactory/api/system/ping", headers, "")
				if rec.Code != c.status || rec.Header().Get("Retry-After") != c.retryAfter {
					t.Errorf("answer %d, Retry-After %q; want %d, %q",
						rec.Code, rec.Header().Get("Retry-After"), c.status, c.retryAfter)
				}
				if strings.Contains(rec.Body.String(), "driver detail") {
					t.Errorf("the answer names the store's error: %s", rec.Body)
				}
			})
		}
	}
}
