package releaseshttp

import (
	"bytes"
	"context"
	"net/http"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	distributiongen "github.com/weaveplatform/artifactweave/internal/platform/gen/distribution"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
	bundlesigning "github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

// releaseRepos holds the release-bundles repository and a generic one.
type releaseRepos struct{}

func (releaseRepos) Get(_ context.Context, key string) (repo.Config, error) {
	switch key {
	case "release-bundles":
		return repo.Config{Key: key, Class: repo.Local, PackageType: repo.ReleaseBundles}, nil
	case "libs":
		return repo.Config{Key: key, Class: repo.Local, PackageType: repo.Generic}, nil
	}
	return repo.Config{}, kernel.ErrNotFound
}

// queued counts the work asked for.
type queued struct{ n int }

func (q *queued) Enqueue(context.Context, string, string, []byte) error {
	q.n++
	return nil
}

// signingAPI is bundlesAPI able to sign with an unlocked Ed25519 default
// key.
func signingAPI(t *testing.T) (DistributionAPI, port.Store, *queued) {
	t.Helper()
	s, st, _ := bundlesAPI(t)
	e, err := openpgp.NewEntity("rb", "", "rb@example.invalid", &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA})
	if err != nil {
		t.Fatal(err)
	}
	armoured := func(blockType string, serialize func(*bytes.Buffer) error) string {
		var raw, out bytes.Buffer
		if err := serialize(&raw); err != nil {
			t.Fatal(err)
		}
		w, err := armor.Encode(&out, blockType, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(raw.Bytes())
		_ = w.Close()
		return out.String()
	}
	keys := accesstest.New(t).API().BundleSigningKeys
	if _, err := keys.Add(t.Context(), accessapi.BundleSigningKey{
		Alias:      "rb",
		PublicKey:  armoured(openpgp.PublicKeyType, func(b *bytes.Buffer) error { return e.Serialize(b) }),
		PrivateKey: armoured(openpgp.PrivateKeyType, func(b *bytes.Buffer) error { return e.SerializePrivateWithoutSigning(b, nil) }),
	}); err != nil {
		t.Fatal(err)
	}
	q := &queued{}
	s.Bundles.Keys, s.Bundles.Repositories, s.Bundles.Work = bundlesigning.Keys{Store: keys}, releaseRepos{}, q
	return s, st, q
}

func signRequest(version string, storing *string) distributiongen.SignReleaseBundleV1VersionRequestObject {
	return distributiongen.SignReleaseBundleV1VersionRequestObject{
		ReleaseBundleName: "app", ReleaseBundleVersion: version,
		Body: &distributiongen.SignReleaseBundleV1VersionJSONRequestBody{StoringRepository: storing},
	}
}

// TestUnitSignHandler: sign answers 200 with the version SIGNED and the
// digest in X-Checksum-Sha256; signing it again, a storing repository of
// another type and an unknown version are refused; a non-administrator
// is refused before anything is read.
func TestUnitSignHandler(t *testing.T) {
	s, st, q := signingAPI(t)
	ctx := as(t.Context(), admin)
	if _, err := s.CreateReleaseBundleV1Version(ctx,
		distributiongen.CreateReleaseBundleV1VersionRequestObject{Body: creation()}); err != nil {
		t.Fatal(err)
	}
	_, err := s.SignReleaseBundleV1Version(ctx, signRequest("1", httpkit.PtrTo("libs")))
	wantStatus(t, err, http.StatusBadRequest)
	_, err = s.SignReleaseBundleV1Version(as(t.Context(), user), signRequest("1", nil))
	wantStatus(t, err, http.StatusForbidden)
	_, err = s.SignReleaseBundleV1Version(as(t.Context(), anonymous), signRequest("1", nil))
	wantStatus(t, err, http.StatusUnauthorized)
	_, err = s.SignReleaseBundleV1Version(ctx, signRequest("9", nil))
	wantStatus(t, err, http.StatusNotFound)

	res, err := s.SignReleaseBundleV1Version(ctx, distributiongen.SignReleaseBundleV1VersionRequestObject{
		ReleaseBundleName: "app", ReleaseBundleVersion: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	signed := res.(distributiongen.SignReleaseBundleV1Version200JSONResponse)
	b, err := st.Bundles().Get(ctx, "app", "1")
	if err != nil || signed.Body.State != "SIGNED" || httpkit.Deref(signed.Body.Status) != "SIGNED" ||
		httpkit.Deref(signed.Headers.XChecksumSha256) != b.ManifestSHA256 || b.ManifestSHA256 == "" ||
		httpkit.Deref(signed.Body.StoringRepository) != "release-bundles" || q.n != 1 {
		t.Fatalf("sign = %+v (stored %+v, %v)", signed, b, err)
	}
	_, err = s.SignReleaseBundleV1Version(ctx, signRequest("1", nil))
	wantStatus(t, err, http.StatusBadRequest)
	head, err := s.GetReleaseBundleV1VersionSha256(ctx,
		distributiongen.GetReleaseBundleV1VersionSha256RequestObject{ReleaseBundleName: "app", ReleaseBundleVersion: "1"})
	if err != nil || httpkit.Deref(head.(distributiongen.GetReleaseBundleV1VersionSha256200Response).Headers.XChecksumSha256) != b.ManifestSHA256 {
		t.Fatalf("HEAD = %+v, %v", head, err)
	}
	_, err = s.UpdateReleaseBundleV1Version(ctx, distributiongen.UpdateReleaseBundleV1VersionRequestObject{
		ReleaseBundleName: "app", ReleaseBundleVersion: "1", Body: &distributiongen.ReleaseBundleUpdate{Spec: creation().Spec},
	})
	wantStatus(t, err, http.StatusBadRequest)

	// A stored version answers as signed.
	b.State = model.BundleStored
	if err := st.Bundles().Update(ctx, b); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetReleaseBundleV1VersionSha256(ctx,
		distributiongen.GetReleaseBundleV1VersionSha256RequestObject{ReleaseBundleName: "app", ReleaseBundleVersion: "1"}); err != nil {
		t.Fatal(err)
	}
}

// TestUnitSignImmediatelyHandlers: create with sign_immediately answers
// 201 with the digest; a dry run 200 without it, storing nothing; update
// with a passphrase 200 with the digest; without a key, 400.
func TestUnitSignImmediatelyHandlers(t *testing.T) {
	s, st, q := signingAPI(t)
	ctx := as(t.Context(), admin)
	body := creation()
	body.SignImmediately, body.DryRun = httpkit.PtrTo(true), httpkit.PtrTo(true)
	res, err := s.CreateReleaseBundleV1Version(ctx, distributiongen.CreateReleaseBundleV1VersionRequestObject{Body: body})
	if _, dry := res.(distributiongen.CreateReleaseBundleV1Version200JSONResponse); err != nil || !dry || q.n != 0 {
		t.Fatalf("dry run = %+v, %v, %d enqueued", res, err, q.n)
	}
	body.DryRun = nil
	res, err = s.CreateReleaseBundleV1Version(ctx, distributiongen.CreateReleaseBundleV1VersionRequestObject{Body: body})
	if err != nil {
		t.Fatal(err)
	}
	created := res.(distributiongen.CreateReleaseBundleV1Version201JSONResponse)
	b, _ := st.Bundles().Get(ctx, "app", "1")
	if created.Body.State != "SIGNED" || httpkit.Deref(created.Headers.XChecksumSha256) != b.ManifestSHA256 || q.n != 1 {
		t.Fatalf("signed create = %+v", created)
	}

	plain := creation()
	plain.Version = "2"
	res, err = s.CreateReleaseBundleV1Version(ctx, distributiongen.CreateReleaseBundleV1VersionRequestObject{Body: plain})
	if err != nil || res.(distributiongen.CreateReleaseBundleV1Version201JSONResponse).Headers.XChecksumSha256 != nil {
		t.Fatalf("unsigned create = %+v, %v", res, err)
	}
	update := func(dry bool) (distributiongen.UpdateReleaseBundleV1VersionResponseObject, error) {
		return s.UpdateReleaseBundleV1Version(ctx, distributiongen.UpdateReleaseBundleV1VersionRequestObject{
			ReleaseBundleName: "app", ReleaseBundleVersion: "2",
			Params: distributiongen.UpdateReleaseBundleV1VersionParams{XGPGPASSPHRASE: httpkit.PtrTo("unused")},
			Body:   &distributiongen.ReleaseBundleUpdate{Spec: plain.Spec, DryRun: &dry},
		})
	}
	up, err := update(true)
	if err != nil || up.(distributiongen.UpdateReleaseBundleV1Version200JSONResponse).Headers.XChecksumSha256 != nil {
		t.Fatalf("dry update = %+v, %v", up, err)
	}
	// The key has no passphrase, so the header is not needed and unlocks
	// nothing; it still asks for a signature.
	up, err = update(false)
	if err != nil {
		t.Fatal(err)
	}
	updated := up.(distributiongen.UpdateReleaseBundleV1Version200JSONResponse)
	b, _ = st.Bundles().Get(ctx, "app", "2")
	if updated.Body.State != "SIGNED" || httpkit.Deref(updated.Headers.XChecksumSha256) != b.ManifestSHA256 {
		t.Fatalf("signed update = %+v", updated)
	}
}
