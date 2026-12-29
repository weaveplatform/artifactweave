package artifactshttp

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// faultyKeys fails every read of a key pair with err.
type faultyKeys struct {
	accessapi.Keys
	err error
}

func (k faultyKeys) Keypair(context.Context, string) (accessapi.Keypair, error) {
	return accessapi.Keypair{}, k.err
}

// keyPairCall is one of the key pair operations on the repository key,
// called as the generated server calls it.
type keyPairCall struct {
	name string
	call func(ctx context.Context, s ArtifactoryAPI, key string) error
}

func keyPairCalls() []keyPairCall {
	pair := "pair"
	return []keyPairCall{
		{"set", func(ctx context.Context, s ArtifactoryAPI, key string) error {
			_, err := s.SetRepositoryKey(ctx, artgen.SetRepositoryKeyRequestObject{RepoName: key, Body: &pair})
			return err
		}},
		{"set primary", func(ctx context.Context, s ArtifactoryAPI, key string) error {
			_, err := s.SetPrimaryKey(ctx, artgen.SetPrimaryKeyRequestObject{RepoName: key, Body: &pair})
			return err
		}},
		{"set secondary", func(ctx context.Context, s ArtifactoryAPI, key string) error {
			_, err := s.SetSecondaryKey(ctx, artgen.SetSecondaryKeyRequestObject{RepoName: key, Body: &pair})
			return err
		}},
		{"promote", func(ctx context.Context, s ArtifactoryAPI, key string) error {
			_, err := s.PromoteSecondaryKey(ctx, artgen.PromoteSecondaryKeyRequestObject{RepoName: key})
			return err
		}},
		{"delete primary", func(ctx context.Context, s ArtifactoryAPI, key string) error {
			_, err := s.DeletePrimaryKey(ctx, artgen.DeletePrimaryKeyRequestObject{RepoName: key})
			return err
		}},
		{"delete secondary", func(ctx context.Context, s ArtifactoryAPI, key string) error {
			_, err := s.DeleteSecondaryKey(ctx, artgen.DeleteSecondaryKeyRequestObject{RepoName: key})
			return err
		}},
		{"delete named", func(ctx context.Context, s ArtifactoryAPI, key string) error {
			_, err := s.DeleteRepositoryKey(ctx, artgen.DeleteRepositoryKeyRequestObject{RepoName: key, KeyName: pair})
			return err
		}},
		{"download primary", func(ctx context.Context, s ArtifactoryAPI, key string) error {
			_, err := s.DownloadPrimaryKey(ctx, artgen.DownloadPrimaryKeyRequestObject{RepoName: key})
			return err
		}},
		{"download secondary", func(ctx context.Context, s ArtifactoryAPI, key string) error {
			_, err := s.DownloadSecondaryPublicKey(ctx, artgen.DownloadSecondaryPublicKeyRequestObject{RepoName: key})
			return err
		}},
	}
}

// keyPairFixture is a store whose repository "signed" names "pair" in both
// slots, with the access module over it and an administrator's context.
func keyPairFixture(t *testing.T) (*inmem.Store, accessapi.API, context.Context) {
	t.Helper()
	db := inmem.New()
	cheapSeed(t, db)
	ctx := t.Context()
	if err := db.Keys().CreateKeypair(ctx, accessapi.Keypair{
		Name: "pair", Alias: "pair", Type: accessapi.KeypairRSA,
	}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []repo.Config{
		{Key: "signed", Class: repo.Local, PrimaryKeyPairRef: "pair", SecondaryKeyPairRef: "pair"},
		{Key: "view", Class: repo.Virtual, Repositories: []string{"signed"}},
	} {
		if err := db.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	access := accesstest.Over(t, db)
	p, err := access.API().Authenticator.Basic(ctx, "admin", "pw")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := access.Authorize(ctx, p, false)
	if err != nil {
		t.Fatal(err)
	}
	return db, access.API(), admin
}

func wantKeyPairStatus(t *testing.T, name string, err error, status int) {
	t.Helper()
	var e *apierror.Error
	if !errors.As(err, &e) || e.Status != status {
		t.Errorf("%s: %v, want status %d", name, err, status)
	}
}

// Without a principal, which the router always supplies, every key pair
// operation refuses, and so does each without a store.
func TestUnitRepositoryKeyPairsNeedPrincipalAndStore(t *testing.T) {
	db, access, admin := keyPairFixture(t)
	for _, c := range keyPairCalls() {
		err := c.call(t.Context(), newArtifactoryAPI(Config{Store: db, Access: access}), "signed")
		if !errors.Is(err, kernel.ErrUnauthenticated) {
			t.Errorf("%s without a principal: %v", c.name, err)
		}
		if err := c.call(admin, newArtifactoryAPI(Config{Access: access}), "signed"); err == nil {
			t.Errorf("%s without a store succeeded", c.name)
		}
	}
}

// A store or key pair read that fails is a 500, not one of the refusals
// that would tell the client its repository or pair is gone.
func TestUnitRepositoryKeyPairsStoreFaults(t *testing.T) {
	db, access, admin := keyPairFixture(t)
	broken := newArtifactoryAPI(Config{
		Store: faultyStore{Store: db, fail: map[string]bool{"get:signed": true}}, Access: access,
	})
	for _, c := range keyPairCalls() {
		wantKeyPairStatus(t, c.name, c.call(admin, broken, "signed"), http.StatusInternalServerError)
	}
	for status, fault := range map[int]error{
		http.StatusInternalServerError: errBoom,
		// Deleted between the read of the configuration and the pair's.
		http.StatusNotFound: kernel.ErrNotFound,
	} {
		faulty := access
		faulty.Keys = faultyKeys{Keys: access.Keys, err: fault}
		s := newArtifactoryAPI(Config{Store: db, Access: faulty})
		_, err := s.DownloadPrimaryKey(admin, artgen.DownloadPrimaryKeyRequestObject{RepoName: "signed"})
		wantKeyPairStatus(t, "download with a failing pair", err, status)
	}
	// The pair itself is stored without a public half.
	_, err := newArtifactoryAPI(Config{Store: db, Access: access}).
		DownloadPrimaryKey(admin, artgen.DownloadPrimaryKeyRequestObject{RepoName: "signed"})
	wantKeyPairStatus(t, "download of a pair without a public half", err, http.StatusNotFound)
}

// The download's read gate answers 500 when the caller's rights or a
// virtual repository's members cannot be read.
func TestUnitRepositoryKeyPairDownloadGateFaults(t *testing.T) {
	db, access, admin := keyPairFixture(t)
	download := func(ctx context.Context, s ArtifactoryAPI, key string) error {
		_, err := s.DownloadPrimaryKey(ctx, artgen.DownloadPrimaryKeyRequestObject{RepoName: key})
		return err
	}
	noRights := access
	noRights.Authorizer = &accessapitest.Authorizer{
		DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
			return nil, errBoom
		},
	}
	// A principal without the decider that Authorize stores beside it.
	bare := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	wantKeyPairStatus(t, "failing authorizer",
		download(bare, newArtifactoryAPI(Config{Store: db, Access: noRights}), "signed"),
		http.StatusInternalServerError)

	reader := accessapi.WithCaller(admin, kernel.Principal{Name: "reader"}, &accessapitest.Decider{})
	broken := newArtifactoryAPI(Config{
		Store: faultyStore{Store: db, fail: map[string]bool{"get:signed": true}}, Access: access,
	})
	wantKeyPairStatus(t, "failing member", download(reader, broken, "view"), http.StatusInternalServerError)
}

// A setter called without a body, which the generated server never does,
// is refused as an empty one is.
func TestUnitRepositoryKeyPairNameWithoutBody(t *testing.T) {
	_, err := keyPairName(nil)
	wantKeyPairStatus(t, "no body", err, http.StatusBadRequest)
}
