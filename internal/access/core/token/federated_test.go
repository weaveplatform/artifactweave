package token

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

const (
	sourceID = "jfrt@00000000-0000-4000-8000-0000000000aa"
	otherID  = "jfrt@00000000-0000-4000-8000-0000000000bb"
)

// instanceWorld is a token service on its own store whose instance is id.
func instanceWorld(t *testing.T, id string, c *clock) (*Service, *inmem.Store) {
	t.Helper()
	db := inmem.New()
	if err := db.Instance().Init(context.Background(), instance.InstanceIdentity{
		InstanceID: id, ProtocolVersion: 1,
	}); err != nil {
		t.Fatal(err)
	}
	return newService(t, db, c), db
}

// arrive stores rec on db as Access Federation would deliver it from
// origin (AFED-03).
func arrive(t *testing.T, db *inmem.Store, rec Issued, origin string) {
	t.Helper()
	r := rec.Record
	r.Origin = origin
	if err := db.Tokens().Create(context.Background(), r); err != nil {
		t.Fatal(err)
	}
}

func shared(t *testing.T, s *Service) []accessapi.TokenKey {
	t.Helper()
	keys, err := s.SharedKeys(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

// TestUnitFederatedTokenKeys: a peer's shared keys verify its tokens here
// only while a record of that peer's origin exists; they never sign, never
// verify another origin's records, and go when the peer's keys are dropped.
func TestUnitFederatedTokenKeys(t *testing.T) {
	ctx := context.Background()
	c := &clock{t: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)}
	src, _ := instanceWorld(t, sourceID, c)
	dst, db, _ := world(t)
	dst.now = c.now
	activeBefore := dst.keys.active

	keys := shared(t, src)
	if len(keys) != 1 || keys[0].Kid != src.keys.active || !keys[0].ValidUntil.IsZero() ||
		!strings.HasPrefix(keys[0].PublicKey, "-----BEGIN PUBLIC KEY-----") {
		t.Fatalf("shared keys %+v", keys)
	}
	if err := dst.ImportPeerKeys(ctx, sourceID, keys); err != nil {
		t.Fatal(err)
	}

	// The imported key is stored under its own alias with no private key,
	// and neither signs nor joins the local keyset.
	rows, err := db.Keys().SigningKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var imported int
	for _, k := range rows {
		if strings.HasPrefix(k.Alias, federatedPrefix) {
			imported++
			if k.Alias != federatedAlias(sourceID, keys[0].Kid) || k.PrivateKey != "" {
				t.Fatalf("imported row %s holds a private key or a bad alias", k.Alias)
			}
		}
	}
	if err := dst.reload(ctx); err != nil {
		t.Fatal(err)
	}
	if imported != 1 || dst.keys.active != activeBefore || len(dst.keys.public) != 1 {
		t.Fatalf("imported %d, active %s (was %s), local keys %d", imported, dst.keys.active, activeBefore, len(dst.keys.public))
	}
	local := issue(t, dst, Request{})
	if _, err := dst.Verify(ctx, local.AccessToken); err != nil {
		t.Fatalf("signing here after an import: %v", err)
	}
	got, err := dst.PeerKeys(ctx, sourceID)
	if err != nil || len(got) != 1 || got[0].Kid != keys[0].Kid {
		t.Fatalf("peer keys %+v, %v", got, err)
	}

	// A key alone authorizes nothing: no record, or a record of another
	// origin, refuses the token.
	fed := issue(t, src, Request{ExpiresIn: dur(time.Hour)})
	invalid(t, dst, fed.AccessToken, "no federated record")
	arrive(t, db, fed, "")
	invalid(t, dst, fed.AccessToken, "a record of this instance's origin")
	if err := db.Tokens().Delete(ctx, fed.Record.ID); err != nil {
		t.Fatal(err)
	}
	arrive(t, db, fed, otherID)
	invalid(t, dst, fed.AccessToken, "a record of another peer's origin")
	if err := db.Tokens().Delete(ctx, fed.Record.ID); err != nil {
		t.Fatal(err)
	}
	arrive(t, db, fed, sourceID)
	if rec, err := dst.Verify(ctx, fed.AccessToken); err != nil || rec.Origin != sourceID {
		t.Fatalf("a federated token with its record: %+v, %v", rec, err)
	}

	// This instance's keys never vouch for a peer's record.
	mine := issue(t, dst, Request{})
	if err := db.Tokens().Delete(ctx, mine.Record.ID); err != nil {
		t.Fatal(err)
	}
	arrive(t, db, mine, sourceID)
	invalid(t, dst, mine.AccessToken, "a local token whose record claims a peer origin")

	// A peer's registry token has no record, so its key cannot vouch.
	reg, err := src.IssueRegistry(ctx, RegistryRequest{
		Username: "alice", ExpiresIn: time.Minute, Identity: kernel.IdentityStored,
	})
	if err != nil {
		t.Fatal(err)
	}
	invalid(t, dst, reg.AccessToken, "a peer's registry token")

	// A token signed with the source's key that names another issuer
	// looks for that issuer's key, which was never shared.
	forged := reissue(t, src, fed, "jfac@"+strings.TrimPrefix(otherID, "jfrt@"))
	invalid(t, dst, forged, "a source-signed token naming another issuer")

	// Rotation on the source: the new set carries the retired key until the
	// source's tokens expire, and replaces the imported one.
	var rotated int
	src.OnRotate(func(context.Context) { rotated++ })
	if err := src.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	keys = shared(t, src)
	// On the test's fixed clock the two kids differ only in their random
	// part, so their order is not the rotation's: count instead.
	var retired, active []string
	for _, k := range keys {
		if k.ValidUntil.IsZero() {
			active = append(active, k.Kid)
		} else {
			retired = append(retired, k.Kid)
		}
	}
	if rotated != 1 || len(retired) != 1 || len(active) != 1 {
		t.Fatalf("after rotation: %d callbacks, retired %v, active %v", rotated, retired, active)
	}
	newer := issue(t, src, Request{ExpiresIn: dur(time.Hour)})
	arrive(t, db, newer, sourceID)
	invalid(t, dst, newer.AccessToken, "a token signed with a key not yet re-shared")
	if err := dst.ImportPeerKeys(ctx, sourceID, keys); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{fed.AccessToken, newer.AccessToken} {
		if _, err := dst.Verify(ctx, raw); err != nil {
			t.Fatalf("after re-sharing: %v", err)
		}
	}
	// Past its validity the retired key stops verifying, as on the source.
	c.add(2 * time.Hour)
	if _, err := dst.peerKey(ctx, sourceID, retired[0]); !errors.Is(err, authn.ErrInvalidToken) {
		t.Fatalf("a retired key past its validity: %v", err)
	}
	if _, err := dst.peerKey(ctx, sourceID, active[0]); err != nil {
		t.Fatalf("the active key: %v", err)
	}

	// Dropping the peer's keys ends verification of its tokens at once.
	if err := dst.DropPeerKeys(ctx, sourceID); err != nil {
		t.Fatal(err)
	}
	newer2 := issue(t, src, Request{ExpiresIn: dur(time.Hour)})
	arrive(t, db, newer2, sourceID)
	invalid(t, dst, newer2.AccessToken, "a dropped peer's token")
	if got, err := dst.PeerKeys(ctx, sourceID); err != nil || len(got) != 0 {
		t.Fatalf("peer keys after drop %+v, %v", got, err)
	}
	rows, _ = db.Keys().SigningKeys(ctx)
	for _, k := range rows {
		if strings.HasPrefix(k.Alias, federatedPrefix) {
			t.Fatalf("%s survived the drop", k.Alias)
		}
	}
	if err := dst.DropPeerKeys(ctx, sourceID); err != nil {
		t.Fatalf("dropping nothing: %v", err)
	}
}

// reissue re-signs fed's claims with src's active key under issuer iss.
func reissue(t *testing.T, src *Service, fed Issued, iss string) string {
	t.Helper()
	p, err := parse(fed.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	var c claims
	if err := json.Unmarshal(p.payload, &c); err != nil {
		t.Fatal(err)
	}
	c.Iss = iss
	raw, err := sign(src.keys.priv, src.keys.active, c)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestUnitImportPeerKeysRefusals: a malformed key set is refused whole and
// changes nothing; only the public half of a PEM is ever kept.
func TestUnitImportPeerKeysRefusals(t *testing.T) {
	ctx := context.Background()
	c := &clock{t: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)}
	src, _ := instanceWorld(t, sourceID, c)
	dst, db, _ := world(t)
	good := shared(t, src)[0]
	priv, err := rsa.GenerateKey(rand.Reader, testBits)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	privPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	many := make([]accessapi.TokenKey, accessapi.MaxPeerTokenKeys+1)
	for i := range many {
		many[i] = good
	}
	for name, tc := range map[string]struct {
		peer string
		keys []accessapi.TokenKey
	}{
		"bad peer":      {"peer", []accessapi.TokenKey{good}},
		"bad kid":       {sourceID, []accessapi.TokenKey{{Kid: "a-b", PublicKey: good.PublicKey}}},
		"empty kid":     {sourceID, []accessapi.TokenKey{{PublicKey: good.PublicKey}}},
		"duplicate kid": {sourceID, []accessapi.TokenKey{good, good}},
		"private key":   {sourceID, []accessapi.TokenKey{{Kid: "k1", PublicKey: privPEM}}},
		"not a PEM":     {sourceID, []accessapi.TokenKey{{Kid: "k1", PublicKey: "key"}}},
		"too many":      {sourceID, many},
	} {
		if err := dst.ImportPeerKeys(ctx, tc.peer, tc.keys); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	rows, _ := db.Keys().SigningKeys(ctx)
	if len(rows) != 1 {
		t.Fatalf("a refused import stored %d keys", len(rows)-1)
	}

	// A public key followed by a private one keeps only the public key.
	withPrivate := good
	withPrivate.PublicKey += privPEM
	if err := dst.ImportPeerKeys(ctx, sourceID, []accessapi.TokenKey{withPrivate}); err != nil {
		t.Fatal(err)
	}
	got, err := dst.PeerKeys(ctx, sourceID)
	if err != nil || len(got) != 1 || strings.Contains(got[0].PublicKey, "PRIVATE") || got[0].PublicKey != good.PublicKey {
		t.Fatalf("stored %+v, %v", got, err)
	}

	// An empty set drops the peer's keys.
	if err := dst.ImportPeerKeys(ctx, sourceID, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := dst.PeerKeys(ctx, sourceID); len(got) != 0 {
		t.Fatalf("an empty import kept %+v", got)
	}

	// A kid that cannot name an alias is unknown, not an error.
	if _, err := dst.peerKey(ctx, sourceID, "a-b"); !errors.Is(err, authn.ErrInvalidToken) {
		t.Fatalf("peerKey with a bad kid: %v", err)
	}
	if peerOfIssuer("jfac@") != "" || peerOfIssuer("other") != "" || peerOfIssuer("jfac@x") != "jfrt@x" {
		t.Fatal("peerOfIssuer")
	}
}
