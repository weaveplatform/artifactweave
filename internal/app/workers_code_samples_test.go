package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// List Code Samples (#2318): platform administrators, or project
// administrators with projectKey (internal/workers/adapters/http tests the
// project cases), get JFrog's reply for a server with no samples source.
const stWrkSamples = "GET /worker/api/v1/code-samples"

var workersCodeSamplesStatusPart = statusPart{
	generated: map[string]bool{stWrkSamples: true},
	tune:      withWorkers,
	rows: func() []statusCase {
		_, path, _ := strings.Cut(stWrkSamples, " ")
		return []statusCase{
			{stWrkSamples, path, "admin", "", 200},
			{stWrkSamples, path, "admin-token", "", 200},
			{stWrkSamples, path + "?projectKey=p1", "admin", "", 200},
			{stWrkSamples, path, "", "", 401},
			{stWrkSamples, path, "anonymous", "", 401},
			{stWrkSamples, path, "forged", "", 401},
			{stWrkSamples, path, "user", "", 403},
			// A projectKey admits only that project's administrators.
			{stWrkSamples, path + "?projectKey=p1", "user", "", 403},
		}
	},
}

var workersCodeSamplesMatrixPart = matrixPart{
	tune: withWorkers,
	rows: func() []matrixRow {
		return []matrixRow{at(stWrkSamples, "", administrators, 200)}
	},
}

// TestAccWorkersCodeSamples: over HTTP, an administrator reads JFrog's
// documented reply for a server with no samples source, byte for byte as
// the generated server encodes it; anonymous gets 401 and a user who
// administers nothing 403, both in the Access envelope the /worker prefix
// selects.
func TestAccWorkersCodeSamples(t *testing.T) {
	h := statusFixture(t, false, withWorkers)
	_, path, _ := strings.Cut(stWrkSamples, " ")
	get := func(user string) (int, string, string) {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		if user != "" {
			req.SetBasicAuth(user, "pw")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()
	}
	status, ctype, body := get("admin")
	if want := `{"data":[],"dataStatus":"unavailable","repoUrl":""}` + "\n"; status != http.StatusOK ||
		ctype != "application/json" || body != want {
		t.Fatalf("admin: %d %q %q, want 200 %q", status, ctype, body, want)
	}
	for _, c := range []struct {
		user string
		want int
	}{{"", http.StatusUnauthorized}, {"user", http.StatusForbidden}} {
		status, _, body := get(c.user)
		if status != c.want || !strings.HasPrefix(body, `{"errors":[`) {
			t.Errorf("%q: %d %s, want %d in the Access envelope", c.user, status, body, c.want)
		}
	}
}
