package releaseshttp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	distributiongen "github.com/weaveplatform/artifactweave/internal/platform/gen/distribution"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/releases/core/distribution"
)

// memSettings is a settings store over a map that fails every call with err
// when it is set and counts the calls that reach it.
type memSettings struct {
	values map[string]bool
	err    error
	calls  int
}

func (m *memSettings) Settings() settings.SettingsStore { return m }

func (m *memSettings) Get(_ context.Context, key string, into any) error {
	m.calls++
	if m.err != nil {
		return m.err
	}
	v, ok := m.values[key]
	if !ok {
		return kernel.ErrNotFound
	}
	*into.(*bool) = v
	return nil
}

func (m *memSettings) Put(_ context.Context, key string, v any) error {
	m.calls++
	if m.err != nil {
		return m.err
	}
	if m.values == nil {
		m.values = map[string]bool{}
	}
	m.values[key] = v.(bool)
	return nil
}

func (m *memSettings) Delete(context.Context, string) error { return nil }

func (m *memSettings) Keys(context.Context) ([]string, error) { return nil, nil }

const instanceID = "jfrt@01234567-89ab-4cde-8f01-23456789abcd"

func newAPI(st *memSettings) DistributionAPI {
	return DistributionAPI{System: &distribution.System{Store: st, InstanceID: instanceID}}
}

func as(ctx context.Context, p kernel.Principal) context.Context { return kernel.WithPrincipal(ctx, p) }

var (
	admin     = kernel.Principal{Name: "admin", Admin: true}
	user      = kernel.Principal{Name: "user"}
	anonymous = kernel.Principal{Name: "anonymous", Anonymous: true}
)

func wantStatus(t *testing.T, err error, want int) {
	t.Helper()
	var typed *apierror.Error
	if !errors.As(err, &typed) || typed.Status != want {
		t.Fatalf("error %v, want status %d", err, want)
	}
}

// TestUnitDistributionAPIWithoutModule: the zero value, which a router built
// without the module mounts, answers 501 for every operation.
func TestUnitDistributionAPIWithoutModule(t *testing.T) {
	var s DistributionAPI
	ctx := as(t.Context(), admin)
	_, err := s.GetDistributionSystemInfo(ctx, distributiongen.GetDistributionSystemInfoRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = s.DistributionPing(ctx, distributiongen.DistributionPingRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = s.GetDistributionSystemSettings(ctx, distributiongen.GetDistributionSystemSettingsRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = s.UpdateDistributionSystemSettings(ctx, distributiongen.UpdateDistributionSystemSettingsRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
}

// TestUnitDistributionSystemInfo: a user gets the version, the jfds@ service
// id and STABLE; with the store failing, UNSTABLE names the database and
// nothing of the cause. Anonymous and a request without a caller get 401.
func TestUnitDistributionSystemInfo(t *testing.T) {
	st := &memSettings{}
	s := newAPI(st)
	res, err := s.GetDistributionSystemInfo(as(t.Context(), user), distributiongen.GetDistributionSystemInfoRequestObject{})
	if err != nil {
		t.Fatal(err)
	}
	info := res.(distributiongen.GetDistributionSystemInfo200JSONResponse)
	if *info.Version != distribution.Version || *info.ServiceId != "jfds@01234567-89ab-4cde-8f01-23456789abcd" ||
		*info.Status != distributiongen.STABLE || info.Message != nil {
		t.Fatalf("info = %+v", info)
	}

	cause := errors.New("open /var/lib/artifactweave/db: no space")
	st.err = cause
	var noted error
	ctx := httpkit.WithCause(as(t.Context(), user), &noted)
	res, err = s.GetDistributionSystemInfo(ctx, distributiongen.GetDistributionSystemInfoRequestObject{})
	if err != nil {
		t.Fatal(err)
	}
	info = res.(distributiongen.GetDistributionSystemInfo200JSONResponse)
	if *info.Status != distributiongen.UNSTABLE || *info.Message != distribution.ReasonDatabase {
		t.Fatalf("info with the store down = %+v", info)
	}
	if !errors.Is(noted, cause) {
		t.Fatalf("noted cause %v", noted)
	}

	for _, ctx := range []context.Context{t.Context(), as(t.Context(), anonymous)} {
		_, err := s.GetDistributionSystemInfo(ctx, distributiongen.GetDistributionSystemInfoRequestObject{})
		wantStatus(t, err, http.StatusUnauthorized)
	}
}

// TestUnitDistributionPing: OK while the store answers, anonymous included;
// 500 naming the database once it does not; 401 without a caller.
func TestUnitDistributionPing(t *testing.T) {
	st := &memSettings{}
	s := newAPI(st)
	for _, p := range []kernel.Principal{admin, user, anonymous} {
		res, err := s.DistributionPing(as(t.Context(), p), distributiongen.DistributionPingRequestObject{})
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		if err := res.VisitDistributionPingResponse(rec); err != nil {
			t.Fatal(err)
		}
		if got := rec.Body.String(); rec.Code != http.StatusOK || got != `{"message":"OK","status_code":200}`+"\n" {
			t.Fatalf("%s: %d %s", p.Name, rec.Code, got)
		}
	}
	_, err := s.DistributionPing(t.Context(), distributiongen.DistributionPingRequestObject{})
	wantStatus(t, err, http.StatusUnauthorized)

	st.err = kernel.ErrStore
	_, err = s.DistributionPing(as(t.Context(), user), distributiongen.DistributionPingRequestObject{})
	wantStatus(t, err, http.StatusInternalServerError)
	var typed *apierror.Error
	if errors.As(err, &typed); typed.Message != distribution.ReasonDatabase {
		t.Fatalf("message %q", typed.Message)
	}
}

// TestUnitDistributionSettings: an administrator reads the default, replaces
// it and reads it back; a user gets 403 and anonymous 401 before the store
// is read; an unknown field or a wrong type is 400 and stores nothing.
func TestUnitDistributionSettings(t *testing.T) {
	st := &memSettings{}
	s := newAPI(st)
	ctx := as(t.Context(), admin)
	read := func() bool {
		t.Helper()
		res, err := s.GetDistributionSystemSettings(ctx, distributiongen.GetDistributionSystemSettingsRequestObject{})
		if err != nil {
			t.Fatal(err)
		}
		return *res.(distributiongen.GetDistributionSystemSettings200JSONResponse).CallHomeEnabled
	}
	update := func(ctx context.Context, raw string, body *distributiongen.SystemSettings) error {
		t.Helper()
		if raw != "" {
			ctx = httpkit.WithRawBody(ctx, []byte(raw))
		}
		res, err := s.UpdateDistributionSystemSettings(ctx, distributiongen.UpdateDistributionSystemSettingsRequestObject{Body: body})
		if err == nil {
			if _, ok := res.(distributiongen.UpdateDistributionSystemSettings200Response); !ok {
				t.Fatalf("update answered %T", res)
			}
		}
		return err
	}
	if read() {
		t.Fatal("call home on by default")
	}
	on := true
	if err := update(ctx, `{"call_home_enabled":true}`, &distributiongen.SystemSettings{CallHomeEnabled: &on}); err != nil {
		t.Fatal(err)
	}
	if !read() {
		t.Fatal("update not stored")
	}
	// Without the raw body, as a caller outside the router sends it, the
	// bound body is used.
	off := false
	if err := update(ctx, "", &distributiongen.SystemSettings{CallHomeEnabled: &off}); err != nil || read() {
		t.Fatalf("bound update: %v", err)
	}

	for _, raw := range []string{`{"call_home_enabled":true,"extra":1}`, `{"call_home_enabled":"yes"}`} {
		wantStatus(t, update(ctx, raw, &distributiongen.SystemSettings{}), http.StatusBadRequest)
	}
	if read() {
		t.Fatal("a refused update was stored")
	}

	calls := st.calls
	for _, c := range []struct {
		ctx  context.Context
		want int
	}{
		{t.Context(), http.StatusUnauthorized},
		{as(t.Context(), anonymous), http.StatusUnauthorized},
		{as(t.Context(), user), http.StatusForbidden},
	} {
		_, err := s.GetDistributionSystemSettings(c.ctx, distributiongen.GetDistributionSystemSettingsRequestObject{})
		wantStatus(t, err, c.want)
		wantStatus(t, update(c.ctx, `{"call_home_enabled":true}`, &distributiongen.SystemSettings{CallHomeEnabled: &on}), c.want)
	}
	if st.calls != calls {
		t.Fatal("a refused caller reached the store")
	}

	st.err = errors.New("database is closed")
	_, err := s.GetDistributionSystemSettings(ctx, distributiongen.GetDistributionSystemSettingsRequestObject{})
	wantStatus(t, err, http.StatusInternalServerError)
	wantStatus(t, update(ctx, `{"call_home_enabled":true}`, &distributiongen.SystemSettings{CallHomeEnabled: &on}), http.StatusInternalServerError)
}

func TestUnitKeepsSettingsBody(t *testing.T) {
	for _, c := range []struct {
		method, path string
		want         bool
	}{
		{http.MethodPost, "/distribution/api/v1/system/settings", true},
		{http.MethodGet, "/distribution/api/v1/system/settings", false},
		{http.MethodPost, "/distribution/api/v1/system/ping", false},
	} {
		if got := KeepsSettingsBody(httptest.NewRequest(c.method, c.path, nil)); got != c.want {
			t.Errorf("%s %s: %t", c.method, c.path, got)
		}
	}
}
