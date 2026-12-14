package pushhttp

import (
	"bytes"
	"context"
	"encoding/pem"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation/revocationtest"
	platforminmem "github.com/weaveplatform/artifactweave/internal/platform/store/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

func TestUnitPushRevocation(t *testing.T) {
	revocationtest.Cases(t, revocationtest.New(t), "push", func(t *testing.T, certs *revocationtest.Fixture, s *revocation.Set) func() error {
		dest := &fixture{items: map[string]fixtureItem{"test": {body: []byte("test")}}}
		routes := chi.NewRouter()
		routes.HandleFunc("/*", dest.serve)
		dest.url = certs.Server(t, routes).URL
		st := platforminmem.New(memtx.New())
		f, err := New(
			st,
			Options{
				Revocation:            s,
				RevisionKey:           bytes.Repeat([]byte{7}, 32),
				RootCAsPEM:            pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certs.Root.Cert.Raw}),
				AllowedPrivateOrigins: []string{dest.url},
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(f.Close)
		var conn port.PushConnection
		if err := st.Tx(t.Context(), func(ctx context.Context) error {
			var err error
			conn, err = f.Connection(ctx, fixtureTarget(dest.url))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return func() error { _, err := conn.Inspect(t.Context(), "test"); return err }
	})
}
