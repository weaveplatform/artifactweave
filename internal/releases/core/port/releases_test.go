package port

import (
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// A bundle page takes the default limit when none is given, is capped at the
// maximum, and refuses a negative offset.
func TestUnitBundlePageNormalize(t *testing.T) {
	for _, c := range []struct {
		in, want BundlePage
	}{
		{BundlePage{}, BundlePage{Limit: kernel.DefaultLimit}},
		{BundlePage{Offset: 3, Limit: -1}, BundlePage{Offset: 3, Limit: kernel.DefaultLimit}},
		{BundlePage{Limit: kernel.MaxLimit + 1}, BundlePage{Limit: kernel.MaxLimit}},
		{BundlePage{Offset: 7, Limit: 2}, BundlePage{Offset: 7, Limit: 2}},
	} {
		if got, err := c.in.Normalize(); err != nil || got != c.want {
			t.Errorf("Normalize(%+v) = %+v, %v; want %+v", c.in, got, err, c.want)
		}
	}
	if _, err := (BundlePage{Offset: -1}).Normalize(); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("a negative offset: %v", err)
	}
}
