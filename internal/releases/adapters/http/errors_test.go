package releaseshttp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

func statusOf(t *testing.T, err error) int {
	t.Helper()
	var typed *apierror.Error
	if !errors.As(err, &typed) {
		t.Fatalf("%v is not typed", err)
	}
	return typed.Status
}

// TestUnitAPIErrorMapping: the kernel's errors keep or take their statuses,
// a typed error passes through unchanged, and anything else is a 500 whose
// cause only the log sees.
func TestUnitAPIErrorMapping(t *testing.T) {
	var cause error
	ctx := httpkit.WithCause(t.Context(), &cause)
	if apiError(ctx, nil) != nil {
		t.Fatal("nil error mapped")
	}
	for _, c := range []struct {
		err  error
		want int
	}{
		{fmt.Errorf("get: %w", kernel.ErrNotFound), http.StatusNotFound},
		{fmt.Errorf("create: %w", kernel.ErrConflict), http.StatusConflict},
		{fmt.Errorf("check: %w", kernel.ErrInvalid), http.StatusBadRequest},
		{fmt.Errorf("caller: %w", kernel.ErrForbidden), http.StatusForbidden},
		{fmt.Errorf("caller: %w", kernel.ErrBadCredentials), http.StatusUnauthorized},
		{apierror.New(http.StatusTeapot, "typed"), http.StatusTeapot},
	} {
		if got := statusOf(t, apiError(ctx, c.err)); got != c.want {
			t.Errorf("%v: status %d, want %d", c.err, got, c.want)
		}
	}
	if cause != nil {
		t.Fatalf("a client error noted cause %v", cause)
	}
	fault := errors.New("disk full")
	err := apiError(ctx, fault)
	var typed *apierror.Error
	if !errors.As(err, &typed) || typed.Status != http.StatusInternalServerError || typed.Message != "internal error" {
		t.Fatalf("fault mapped to %v", err)
	}
	if !errors.Is(cause, fault) {
		t.Fatalf("noted cause %v, want %v", cause, fault)
	}
}

func TestUnitAdminOnly(t *testing.T) {
	for _, c := range []struct {
		name string
		ctx  context.Context
		want int
	}{
		{"no caller", t.Context(), http.StatusUnauthorized},
		{"anonymous", kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "anonymous", Anonymous: true}), http.StatusUnauthorized},
		{"user", kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "user"}), http.StatusForbidden},
	} {
		if got := statusOf(t, adminOnly(c.ctx)); got != c.want {
			t.Errorf("%s: status %d, want %d", c.name, got, c.want)
		}
	}
	if err := adminOnly(kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})); err != nil {
		t.Fatalf("admin refused: %v", err)
	}
}
