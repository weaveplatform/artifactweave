package itemkit_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit/kittest"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// failingProperties is a store whose every read of an item's properties fails
// with err.
type failingProperties struct {
	*inmem.Store
	err error
}

func (s failingProperties) Items() port.ItemStore {
	return failedProperties{s.Store.Items(), s.err}
}

type failedProperties struct {
	port.ItemStore
	err error
}

func (p failedProperties) Properties(context.Context, int64) (model.Properties, error) {
	return nil, p.err
}

// A download that could not read the store because it stayed busy asks the
// client to come back in a second (decision 0043). Any other failure of the
// store stays a 500 without that promise. A trace names the same status.
func TestUnitDownloadFromABusyStore(t *testing.T) {
	w := kittest.New(t, inmem.New())
	w.Put(t, w.Local, false, "a.txt", []byte("local"))
	for _, tc := range []struct {
		name       string
		err        error
		status     int
		retryAfter string
	}{
		{"a statement waited in vain", fmt.Errorf("properties: %w: %w", kernel.ErrStore, kernel.ErrStoreBusy), http.StatusServiceUnavailable, "1"},
		{"a transaction could not begin", fmt.Errorf("begin: %w", kernel.ErrStoreBusy), http.StatusServiceUnavailable, "1"},
		{"another failure", fmt.Errorf("properties: %w: %w", kernel.ErrStore, errors.New("disk I/O error")), http.StatusInternalServerError, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := w.Kit(itemkit.Deps{Store: failingProperties{w.Store, tc.err}})
			get := func(target string) *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				k.GetItem(rec, kittest.Request(t, http.MethodGet, "/artifactory/"+target))
				return rec
			}
			rec := get(kittest.LocalKey + "/a.txt;k=v")
			if rec.Code != tc.status || rec.Header().Get("Retry-After") != tc.retryAfter {
				t.Errorf("status %d, Retry-After %q; want %d, %q: %s",
					rec.Code, rec.Header().Get("Retry-After"), tc.status, tc.retryAfter, rec.Body)
			}
			if body := rec.Body.String(); strings.Contains(body, "begin") || strings.Contains(body, "properties:") || strings.Contains(body, "disk") {
				t.Errorf("the store's error reached the client: %s", body)
			}
			want := fmt.Sprintf("Sending a response with the status '%d'", tc.status)
			if rec := get(kittest.LocalKey + "/a.txt;k=v?trace"); !strings.Contains(rec.Body.String(), want) {
				t.Errorf("trace: %s, want %q", rec.Body, want)
			}
		})
	}
}
