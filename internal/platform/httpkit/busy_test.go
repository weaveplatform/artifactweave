package httpkit_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// TestUnitBusyRead: a GET or HEAD whose marked failure a busy store caused
// answers 503 with Retry-After, and the access log gets the failure. A write, an
// unmarked answer and another failure keep theirs.
func TestUnitBusyRead(t *testing.T) {
	busy := fmt.Errorf("begin: %w", kernel.ErrStoreBusy)
	internal := apierror.New(http.StatusInternalServerError, "internal error")
	for _, tc := range []struct {
		name, method string
		err          error
		status       int
	}{
		{"GET", http.MethodGet, httpkit.MarkBusy(busy, internal), http.StatusServiceUnavailable},
		{"HEAD", http.MethodHead, httpkit.MarkBusy(busy, internal), http.StatusServiceUnavailable},
		{"wrapped", http.MethodGet, fmt.Errorf("read: %w", httpkit.MarkBusy(busy, internal)), http.StatusServiceUnavailable},
		{"its own answer", http.MethodGet, httpkit.MarkBusy(busy, busy), http.StatusServiceUnavailable},
		{"mapped twice", http.MethodGet, httpkit.MarkBusy(httpkit.MarkBusy(busy, internal), apierror.New(http.StatusNotFound, "not found")), http.StatusServiceUnavailable},
		{"mapped twice for a PUT", http.MethodPut, httpkit.MarkBusy(httpkit.MarkBusy(busy, internal), internal), http.StatusInternalServerError},
		{"PUT", http.MethodPut, httpkit.MarkBusy(busy, internal), http.StatusInternalServerError},
		{"POST", http.MethodPost, httpkit.MarkBusy(busy, busy), http.StatusInternalServerError},
		{"not marked", http.MethodGet, busy, http.StatusInternalServerError},
		{"another failure", http.MethodGet, httpkit.MarkBusy(kernel.ErrStore, internal), http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cause error
			r := httptest.NewRequestWithContext(httpkit.WithCause(t.Context(), &cause), tc.method, "/artifactory/a/b", nil)
			rec := httptest.NewRecorder()
			httpkit.WriteErr(rec, r, tc.err)
			retryAfter := ""
			if tc.status == http.StatusServiceUnavailable {
				retryAfter = "1"
				if cause == nil {
					t.Error("the access log has no cause")
				}
			}
			if rec.Code != tc.status || rec.Header().Get("Retry-After") != retryAfter {
				t.Errorf("status %d, Retry-After %q; want %d, %q", rec.Code, rec.Header().Get("Retry-After"), tc.status, retryAfter)
			}
			if strings.Contains(rec.Body.String(), "begin") {
				t.Errorf("the store's error reached the client: %s", rec.Body)
			}
		})
	}
}

// TestUnitMarkBusyKeepsTheAnswer: the mark hides nothing from errors.As and
// errors.Is, no failure stays none, and an answer to another failure is
// returned as it is.
func TestUnitMarkBusyKeepsTheAnswer(t *testing.T) {
	answer := apierror.New(http.StatusInternalServerError, "internal error")
	marked := httpkit.MarkBusy(kernel.ErrStoreBusy, answer)
	var typed *apierror.Error
	if !errors.As(marked, &typed) || typed != answer || marked.Error() != answer.Error() {
		t.Errorf("marked answer %v, want %v", marked, answer)
	}
	// Mapping an answer again adds no mark that the first mapping did not set.
	if err := httpkit.MarkBusy(answer, answer); err != error(answer) { //nolint:errorlint // the same error
		t.Errorf("an unmarked answer became %v", err)
	}
	if err := httpkit.MarkBusy(kernel.ErrStoreBusy, nil); err != nil {
		t.Errorf("no answer became %v", err)
	}
	if err := httpkit.MarkBusy(kernel.ErrStore, answer); err != error(answer) { //nolint:errorlint // the same error
		t.Errorf("another failure's answer became %v", err)
	}
}
