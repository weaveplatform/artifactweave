package rpm_test

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraform/terraformtest"
)

func TestAccRPMVirtualMetadataUsesConfiguredGPGKey(t *testing.T) {
	w := newItemWorld(t, false)
	key, err := terraformtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.db.Keys().CreateKeypair(t.Context(), api.Keypair{
		Name: "rpm-gpg", Type: api.KeypairGPG,
		PrivateKey: key.Private, PublicKey: key.Public,
	}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []repo.Config{
		{Key: "rpm-signed-virtual", Class: repo.Virtual, PackageType: repo.RPM, KeyPair: "rpm-gpg"},
		{Key: "rpm-missing-key", Class: repo.Virtual, PackageType: repo.RPM, KeyPair: "absent"},
	} {
		if err := w.db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	base := "/artifactory/rpm-signed-virtual/repodata/repomd.xml"
	manifest := w.do(http.MethodGet, base, "admin", "")
	signature := w.do(http.MethodGet, base+".asc", "admin", "")
	public := w.do(http.MethodGet, base+".key", "admin", "")
	if manifest.Code != http.StatusOK || signature.Code != http.StatusOK ||
		public.Code != http.StatusOK || public.Body.String() != key.Public {
		t.Fatalf("signed virtual metadata status: manifest=%d signature=%d key=%d",
			manifest.Code, signature.Code, public.Code)
	}
	ring, err := openpgp.ReadArmoredKeyRing(strings.NewReader(public.Body.String()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openpgp.CheckArmoredDetachedSignature(
		ring, bytes.NewReader(manifest.Body.Bytes()), bytes.NewReader(signature.Body.Bytes()), nil,
	); err != nil {
		t.Fatalf("dnf-compatible virtual metadata signature failed verification: %v", err)
	}
	// A reference to a pair that is gone leaves the metadata unsigned.
	for file, want := range map[string]int{"repomd.xml": http.StatusOK, "repomd.xml.asc": http.StatusNotFound} {
		if res := w.do(http.MethodGet, "/artifactory/rpm-missing-key/repodata/"+file, "admin", ""); res.Code != want {
			t.Errorf("%s with a missing signing key returned %d, want %d", file, res.Code, want)
		}
	}
}
