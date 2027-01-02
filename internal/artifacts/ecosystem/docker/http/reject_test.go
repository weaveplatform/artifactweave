package dockerhttp

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// A format's refusal keeps its status and message under the registry code
// a client reads for it, and is no fault for the access log.
func TestAccRejectionsKeepTheirStatus(t *testing.T) {
	faults := 0
	g := &Registry{fault: func(*http.Request, error) { faults++ }}
	for _, c := range []struct {
		status int
		code   string
	}{
		{http.StatusNotFound, CodeNameUnknown},
		{http.StatusConflict, CodeDenied},
	} {
		rec := httptest.NewRecorder()
		g.writeErr(rec, httptest.NewRequest(http.MethodPut, "/v2/app/manifests/v1", nil),
			format.Rejectf(c.status, "refused %d", c.status))
		if rec.Code != c.status || !strings.Contains(rec.Body.String(), `"code":"`+c.code+`"`) ||
			!strings.Contains(rec.Body.String(), "refused") {
			t.Errorf("%d: %d %s", c.status, rec.Code, rec.Body)
		}
	}
	if faults != 0 {
		t.Errorf("%d rejections were logged as faults", faults)
	}
}

// TestUnitWriteErrBusyStore: a pull that a busy store failed is asked to retry,
// a push and any other failure keep the 500, and each is logged as a fault.
func TestUnitWriteErrBusyStore(t *testing.T) {
	faults := 0
	g := &Registry{fault: func(*http.Request, error) { faults++ }}
	busy := fmt.Errorf("begin: %w", kernel.ErrStoreBusy)
	for _, c := range []struct {
		method     string
		err        error
		status     int
		retryAfter string
	}{
		{http.MethodGet, busy, http.StatusServiceUnavailable, "1"},
		{http.MethodPut, busy, http.StatusInternalServerError, ""},
		{http.MethodGet, kernel.ErrStore, http.StatusInternalServerError, ""},
	} {
		rec := httptest.NewRecorder()
		g.writeErr(rec, httptest.NewRequest(c.method, "/v2/app/manifests/v1", nil), c.err)
		if rec.Code != c.status || rec.Header().Get("Retry-After") != c.retryAfter {
			t.Errorf("%s %v: %d, Retry-After %q", c.method, c.err, rec.Code, rec.Header().Get("Retry-After"))
		}
	}
	if faults != 3 {
		t.Errorf("%d faults logged, want 3", faults)
	}
}
