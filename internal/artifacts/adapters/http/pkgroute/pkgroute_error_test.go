package pkgroute_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

func TestUnitErrorAbortsMatchingRequestCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var cause error
	r := httptest.NewRequestWithContext(httpkit.WithCause(ctx, &cause), http.MethodGet, "/package", nil)
	faults := 0
	k := pkgroute.Mount(chi.NewRouter(), pkgroute.Options{
		Fault: func(*http.Request, error) { faults++ },
	}, testFormat(nil))
	rec := httptest.NewRecorder()
	rec.Code = 0
	aborted := func() (caught any) {
		defer func() { caught = recover() }()
		k.Error(rec, r, fmt.Errorf("package lookup: %w", ctx.Err()))
		return nil
	}()
	if aborted != http.ErrAbortHandler { //nolint:errorlint // net/http requires this exact sentinel
		t.Fatal("cancelled package handler did not abort", aborted)
	}
	if rec.Code != 0 || rec.Body.Len() != 0 || len(rec.Header()) != 0 ||
		!errors.Is(cause, context.Canceled) || faults != 1 {
		t.Fatal("package handler cancellation published a response or lost its cause", rec.Code, cause, faults)
	}
}

func TestUnitErrorKeepsExplicitProfileAndLiveBackendFailure(t *testing.T) {
	k := pkgroute.Mount(chi.NewRouter(), pkgroute.Options{}, testFormat(nil))
	r := httptest.NewRequest(http.MethodGet, "/package", nil)
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"backend cancellation", context.Canceled, ""},
		{"typed refusal", apierror.New(http.StatusForbidden, "refused"), "{\"error\":\"refused\"}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			k.Error(rec, r, tc.err)
			status := http.StatusInternalServerError
			if tc.want != "" {
				status = http.StatusForbidden
			}
			if rec.Code != status || tc.want != "" && rec.Body.String() != tc.want {
				t.Fatal("package handler changed its explicit profile or live failure", rec.Code, rec.Body)
			}
		})
	}
}

// A package read that a busy store failed answers 503 with Retry-After in the
// protocol's envelope, as it stands or through SourceError, and is still noted
// as a fault. A write keeps its 500, and so does any other failure.
func TestUnitErrorAsksAReadOfABusyStoreToRetry(t *testing.T) {
	faults := 0
	k := pkgroute.Mount(chi.NewRouter(), pkgroute.Options{
		Fault: func(*http.Request, error) { faults++ },
	}, testFormat(nil))
	busy := fmt.Errorf("begin: %w", kernel.ErrStoreBusy)
	for _, tc := range []struct {
		name, method string
		err          error
		status       int
		retryAfter   string
	}{
		{"read", http.MethodGet, busy, http.StatusServiceUnavailable, "1"},
		{"head", http.MethodHead, busy, http.StatusServiceUnavailable, "1"},
		{"remote read", http.MethodGet, pkgroute.SourceError(busy, false), http.StatusServiceUnavailable, "1"},
		{
			"remote cache", http.MethodGet, pkgroute.SourceError(fmt.Errorf("%w: %w", format.ErrStorageFault, busy), false),
			http.StatusServiceUnavailable, "1",
		},
		{"write", http.MethodPut, busy, http.StatusInternalServerError, ""},
		{"another failure", http.MethodGet, kernel.ErrStore, http.StatusInternalServerError, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			faults = 0
			rec := httptest.NewRecorder()
			k.Error(rec, httptest.NewRequest(tc.method, "/package", nil), tc.err)
			if rec.Code != tc.status || rec.Header().Get("Retry-After") != tc.retryAfter || faults != 1 {
				t.Fatalf("status %d, Retry-After %q, %d faults; want %d, %q and one: %s",
					rec.Code, rec.Header().Get("Retry-After"), faults, tc.status, tc.retryAfter, rec.Body)
			}
		})
	}
}
