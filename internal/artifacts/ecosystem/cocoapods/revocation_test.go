package cocoapods

import (
	"crypto/tls"
	"encoding/pem"
	"io"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation/revocationtest"
)

func TestUnitGitRevocation(t *testing.T) {
	revocationtest.Cases(t, revocationtest.New(t), "upstream", func(t *testing.T, f *revocationtest.Fixture, s *revocation.Set) func() error {
		up := fakeupstream.New(t, fakeupstream.Options{TLS: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{f.TLS}}})
		cocoaPodsAuthorityUpstream(t, up, "", nil)
		w := policyFixture(t)
		w.c.PackageType = repo.CocoaPods
		w.c.URL = up.URL
		w.c.ExternalDependenciesEnabled = ptr(true)
		w.c.ExternalDependenciesPatterns = []string{up.URL + "/**"}
		if err := w.db.Repos().Update(t.Context(), w.c); err != nil {
			t.Fatal(err)
		}
		opts := resolveFor(
			t,
			resolverFor(t, w.db, upstream.ResolverOptions{Revocation: s, RootCAsPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.Root.Cert.Raw})}),
			w.c,
		)
		q := w.request("pod/source.tar.gz", source.ResourceKindArtifact)
		q.Resource.CocoaPodsGit = &source.CocoaPodsGitSource{URL: up.URL + "/main.git", Branch: "main"}
		return func() error {
			res, err := FetchCocoaPodsGit(t.Context(), w.p, q, w.permit, opts)
			if err != nil {
				return err
			}
			defer res.Body.Close()
			_, err = io.Copy(io.Discard, res.Body)
			return err
		}
	})
}
