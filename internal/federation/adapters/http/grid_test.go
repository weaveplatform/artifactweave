package federationhttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/topology"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	gridgen "github.com/weaveplatform/artifactweave/internal/platform/gen/grid"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

type jpdLister struct {
	got  topology.Filter
	jpds []api.JPD
	err  error
}

func (l *jpdLister) List(_ context.Context, f topology.Filter) ([]api.JPD, error) {
	l.got = f
	return l.jpds, l.err
}

// TestUnitGridListJPDsWire passes every query filter to the view and writes
// each JPD with all of its fields, empty ones included, and one licence.
func TestUnitGridListJPDsWire(t *testing.T) {
	lister := &jpdLister{jpds: []api.JPD{
		{ID: "jfrt@a", Name: "jfrt@a", URL: "https://a.example", Local: true, Status: api.JPDOnline},
		{
			ID: "jfrt@b", Name: "Berlin", URL: "https://b.example", Status: api.JPDOffline,
			StatusMessage: "The peer has not answered a status read",
			Location:      api.JPDLocation{CityName: "Berlin", CountryCode: "DE"},
		},
	}}
	name, url, tag := "B*", "https://*", "*"
	status := gridgen.ListJPDsParamsStatusOFFLINE
	res, err := GridAPI{JPDs: lister}.ListJPDs(t.Context(), gridgen.ListJPDsRequestObject{
		Params: gridgen.ListJPDsParams{Name: &name, Url: &url, Tag: &tag, Status: &status},
	})
	if err != nil {
		t.Fatal(err)
	}
	if lister.got != (topology.Filter{Name: name, URL: url, Tag: tag, Status: api.JPDOffline}) {
		t.Errorf("filter %+v", lister.got)
	}
	body, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	const want = `[{"base_url":"https://a.example","id":"jfrt@a","licenses":[{"type":"artifactweave"}],"local":true,` +
		`"location":{"city_name":"","country_code":""},"name":"jfrt@a","status":{"code":"ONLINE","message":""},"url":"https://a.example"},` +
		`{"base_url":"https://b.example","id":"jfrt@b","licenses":[{"type":"artifactweave"}],"local":false,` +
		`"location":{"city_name":"Berlin","country_code":"DE"},"name":"Berlin",` +
		`"status":{"code":"OFFLINE","message":"The peer has not answered a status read"},"url":"https://b.example"}]`
	if string(body) != want {
		t.Errorf("body\n%s\nwant\n%s", body, want)
	}
	empty, err := GridAPI{JPDs: &jpdLister{}}.ListJPDs(t.Context(), gridgen.ListJPDsRequestObject{})
	if body, _ := json.Marshal(empty); err != nil || string(body) != "[]" {
		t.Errorf("no JPDs: %s, %v", body, err)
	}
}

// TestUnitGridListJPDsErrors keeps refusals' statuses, names the invalid
// filter in details, hides any other cause behind a 500, and keeps the 501
// without a view.
func TestUnitGridListJPDsErrors(t *testing.T) {
	for _, c := range []struct {
		name   string
		err    error
		status int
	}{
		{"unauthenticated", kernel.ErrUnauthenticated, http.StatusUnauthorized},
		{"forbidden", errors.Join(errors.New("pairing administrator"), kernel.ErrForbidden), http.StatusForbidden},
		{"invalid", topology.ErrInvalidFilter, http.StatusBadRequest},
		{"store", errors.New("database is down"), http.StatusInternalServerError},
		{"typed 500", apierror.New(http.StatusServiceUnavailable, "secret detail"), http.StatusInternalServerError},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := GridAPI{JPDs: &jpdLister{err: c.err}}.ListJPDs(t.Context(), gridgen.ListJPDsRequestObject{})
			var typed *apierror.Error
			if !errors.As(err, &typed) || typed.Status != c.status {
				t.Fatalf("error %v, want status %d", err, c.status)
			}
			if c.status == http.StatusBadRequest {
				if d, _ := typed.Detail.([]string); len(d) != 1 {
					t.Errorf("400 details %v", typed.Detail)
				}
			}
			if c.status == http.StatusInternalServerError && typed.Message != "internal error" {
				t.Errorf("500 discloses %q", typed.Message)
			}
		})
	}
	if _, err := (GridAPI{}).ListJPDs(t.Context(), gridgen.ListJPDsRequestObject{}); !errors.Is(err, apierror.ErrNotImplemented) {
		t.Errorf("without a view: %v", err)
	}
}
