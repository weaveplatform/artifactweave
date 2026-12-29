package smart

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
)

// TestAccSmartSeparateHostAsksThePeerNothing: a read of another host than the
// peer needs no discovery and no properties, so it succeeds while the peer
// fails, and the other host sees no Smart Remote trace.
func TestAccSmartSeparateHostAsksThePeerNothing(t *testing.T) {
	for name, tune := range map[string]func(*repo.Config){
		"content synchronisation": func(*repo.Config) {},
		"synchronize properties": func(c *repo.Config) {
			c.ContentSynchronisation, c.SynchronizeProperties = nil, ptr(true)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := smartFixture(t)
			tune(&w.c)
			w.saveConfig()
			w.reply = func(rw http.ResponseWriter, _ *http.Request) bool {
				rw.WriteHeader(http.StatusInternalServerError)
				return true
			}
			options := w.p.Options
			w.p.Options = func(ctx context.Context, c repo.Config) (remote.Options, error) {
				opts, err := options(ctx, c)
				return remote.Options{
					Revision: opts.Revision,
					CheckURL: func(context.Context, *url.URL) error { return nil },
				}, err
			}
			other := fakeupstream.New(t, fakeupstream.Options{Now: w.clock.Now})
			other.Set("/record", fakeupstream.Resource{Body: []byte("record")})
			q := w.smartRequest()
			q.Resource.Path = "database/record"
			q.Resource.ExternalURL = other.URL + "/record"
			q.Resource.NoCrossOriginAuth = true
			q.Resource.SeparateHost = true
			result, err := w.service.Read(w.ctx, q)
			if err != nil {
				t.Fatal(err)
			}
			if got := w.bytes(result); got != "record" {
				t.Errorf("body %q", got)
			}
			if n := w.peerCalls(); n != 0 {
				t.Errorf("%d requests to the peer", n)
			}
			for _, r := range other.Requests() {
				// The transport marks every upstream request with this process; Smart
				// Remote would add a node for the repository. The record redacts values.
				if n := len(r.Header.Values(SmartOriginHeader)); n != 1 || !r.HeaderMatches(SmartOriginHeader, remote.OriginHostID()) {
					t.Errorf("%d values of %s sent to the other host, want the transport's marker alone", n, SmartOriginHeader)
				}
			}
		})
	}
}
