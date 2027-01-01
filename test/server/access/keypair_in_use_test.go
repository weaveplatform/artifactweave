package access_test

import (
	"net/http"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraform/terraformtest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

// TestAccVirtualIndexesOutliveTheirKeyPair: deleting the pair that virtual
// Debian, RPM, Opkg and Alpine repositories sign with clears their keyPair
// and leaves their indexes served, as captured on JFrog 7.184.0. Each type
// has a repository read before the delete, which may keep its signature for
// its retrieval cache period, and one first read after it, which has none.
// A reference an older version left to a deleted pair does no more harm.
func TestAccVirtualIndexesOutliveTheirKeyPair(t *testing.T) {
	gpg, err := terraformtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	deb := repopath.Read(t, "internal/artifacts/ecosystem/debian/testdata/alpha_1.0_amd64_0.deb")
	ipk := repopath.Read(t, "internal/artifacts/ecosystem/opkg/testdata/464xlat_13_x86_64.ipk")
	formats := []struct {
		kind             repo.PackageType
		name, pair, file string
		signature        string
	}{
		{repo.Debian, "debian", "gpg-used", "dists/stable/Release", "dists/stable/Release.gpg"},
		{repo.RPM, "rpm", "gpg-used", "repodata/repomd.xml", "repodata/repomd.xml.asc"},
		{repo.Opkg, "opkg", "gpg-used", "feed/Packages", "feed/Packages.sig"},
		// An Alpine index carries its signature inside.
		{repo.Alpine, "alpine", "rsa-used", "v3.20/main/x86_64/APKINDEX.tar.gz", ""},
	}
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			w := newPrivacyWorld(t, backend)
			ctx := t.Context()
			q := indexQueue(t, w)
			rsa := testKeys()
			for _, k := range []accessapi.Keypair{
				{Name: "gpg-used", Alias: "g", Type: accessapi.KeypairGPG, PrivateKey: gpg.Private, PublicKey: gpg.Public},
				{Name: "rsa-used", Alias: "r", Type: accessapi.KeypairRSA, PrivateKey: rsa.private, PublicKey: rsa.public},
			} {
				if err := w.rt.Store.Keys().CreateKeypair(ctx, k); err != nil {
					t.Fatal(err)
				}
			}
			for _, f := range formats {
				for _, c := range []repo.Config{
					{Key: f.name + "-local", Class: repo.Local},
					{Key: f.name + "-read", Class: repo.Virtual, Repositories: []string{f.name + "-local"}, KeyPair: f.pair},
					{Key: f.name + "-unread", Class: repo.Virtual, Repositories: []string{f.name + "-local"}, KeyPair: f.pair},
					{Key: f.name + "-stale", Class: repo.Virtual, Repositories: []string{f.name + "-local"}, KeyPair: "long-gone"},
				} {
					c.PackageType = f.kind
					if err := w.rt.Store.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
						t.Fatal(err)
					}
				}
			}
			if r := w.call(t, "PUT", "/artifactory/debian-local/pool/main/a/alpha/alpha_1.0_amd64.deb"+
				";deb.distribution=stable;deb.component=main;deb.architecture=amd64", "admin", string(deb)); r.Code != http.StatusCreated {
				t.Fatalf("deploy: %d %s", r.Code, r.Body)
			}
			reindex(t, w, "/artifactory/api/deb/reindex/debian-local")
			index(t, q, repo.Debian, "debian-local")
			if r := w.call(t, "PUT", "/artifactory/opkg-local/feed/464xlat_13_x86_64.ipk", "admin", string(ipk)); r.Code != http.StatusCreated {
				t.Fatalf("deploy: %d %s", r.Code, r.Body)
			}
			reindex(t, w, "/artifactory/api/opkg/reindex/opkg-local")
			index(t, q, repo.Opkg, "opkg-local")
			status := func(key, file string, want int) {
				t.Helper()
				if r := w.call(t, "GET", "/artifactory/"+key+"/"+file, "admin", ""); r.Code != want {
					t.Errorf("%s/%s: %d, want %d: %.200s", key, file, r.Code, want, r.Body)
				}
			}
			for _, f := range formats {
				status(f.name+"-read", f.file, http.StatusOK)
				if f.signature != "" {
					verifySigned(t, w, signingRepo{f.name + "-read", f.file, f.signature}, gpg.Public)
				}
			}
			for _, name := range []string{"gpg-used", "rsa-used"} {
				wantText(t, w.call(t, "DELETE", "/artifactory/api/security/keypair/"+name, "admin", ""), 200, "OK")
			}
			for _, f := range formats {
				for _, key := range []string{f.name + "-read", f.name + "-unread"} {
					c, err := w.rt.Store.Repos().Get(ctx, key)
					if err != nil || c.KeyPair != "" {
						t.Errorf("%s still names %q, %v", key, c.KeyPair, err)
					}
					if r := w.call(t, "GET", repoPublicRoute+key, "reader", ""); r.Code != http.StatusNotFound {
						t.Errorf("%s has a public key after the delete: %d", key, r.Code)
					}
				}
				for _, key := range []string{f.name + "-read", f.name + "-unread", f.name + "-stale"} {
					status(key, f.file, http.StatusOK)
				}
				if f.signature != "" {
					status(f.name+"-unread", f.signature, http.StatusNotFound)
					status(f.name+"-stale", f.signature, http.StatusNotFound)
				}
			}
		})
	}
}
