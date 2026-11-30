package peers_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccAccessFederationPairingSQLite(t *testing.T) {
	t.Parallel()
	testAccessFederationPairing(t, peers.SQLite)
}

func TestAccAccessFederationPairingPostgres(t *testing.T) {
	t.Parallel()
	testAccessFederationPairing(t, peers.Postgres)
}

// issued is a token an instance issued.
type issued struct{ ID, Value string }

// issue issues the administrator a token with in's own keys. A password
// mints no token over the Access API while token.allow_basic_auth is off,
// its default, so the token comes from the instance's token service.
func issue(t *testing.T, in *peers.Instance) issued {
	t.Helper()
	got, err := in.Access(t).API().Tokens.Issue(t.Context(), accessapi.TokenRequest{Username: peers.AdminUser})
	if err != nil {
		t.Fatalf("%s issues a token: %v", in.Name, err)
	}
	return issued{ID: got.TokenID, Value: got.AccessToken}
}

// bearer is the status in answers a request authenticated by tok alone.
func bearer(t *testing.T, in *peers.Instance, tok issued) int {
	t.Helper()
	status, _, _ := in.DoHeader(t, http.MethodGet, "/access/api/v1/tokens", "",
		http.Header{"Authorization": {"Bearer " + tok.Value}})
	return status
}

// kids lists the kids of the keys in holds from peer, sorted.
func kids(t *testing.T, in *peers.Instance, peer string) []string {
	t.Helper()
	keys, err := in.Access(t).API().TokenKeys.Imported(t.Context(), peer)
	if err != nil {
		t.Fatalf("%s's keys from %s: %v", in.Name, peer, err)
	}
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k.Kid)
	}
	slices.Sort(out)
	return out
}

func sharedKids(t *testing.T, in *peers.Instance) []string {
	t.Helper()
	keys, err := in.Access(t).API().TokenKeys.Shared(t.Context())
	if err != nil {
		t.Fatalf("%s's shared keys: %v", in.Name, err)
	}
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k.Kid)
	}
	slices.Sort(out)
	return out
}

// testAccessFederationPairing pairs two instances for platform-federation
// and access-federation through the service_trust endpoints (AFED-02,
// #2004). An access-federation pairing leaves each instance holding the
// other's token keys under their own alias, public halves only, which
// verify a peer's token only once its record arrived from that peer; a
// rotation on one instance reaches the other, and the unpair drops the
// keys on both.
func testAccessFederationPairing(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{Instances: 2, Driver: driver})
	w := &pairingWorld{t: t, a: c.Instances[0], b: c.Instances[1]}
	aid, bid := w.a.Identity(t).InstanceID, w.b.Identity(t).InstanceID

	// platform-federation pairs and lists, and carries no keys.
	w.expect(w.b, http.MethodPut, stPairing+"platform-federation", tokenBody(w.token(w.a, stAccess+"platform-federation")),
		http.StatusOK, `{"message":"Trust with service platform-federation was established successfully"}`)
	if a, b := w.pairings(w.a, "platform-federation"), w.pairings(w.b, "platform-federation"); a != baseURLs(w.b.URL) || b != baseURLs(w.a.URL) {
		t.Fatal("platform-federation pairings differ from the expected members")
	}
	if len(kids(t, w.a, bid))+len(kids(t, w.b, aid)) != 0 {
		t.Fatal("platform-federation exchanged token keys")
	}

	// access-federation: each holds the other's current key.
	ownA, ownB := sharedKids(t, w.a), sharedKids(t, w.b)
	w.expect(w.b, http.MethodPut, stPairing+"access-federation", tokenBody(w.token(w.a, stAccess+"access-federation")),
		http.StatusOK, `{"message":"Trust with service access-federation was established successfully"}`)
	if a, b := w.pairings(w.a, "access-federation"), w.pairings(w.b, "access-federation"); a != baseURLs(w.b.URL) || b != baseURLs(w.a.URL) {
		t.Fatal("access-federation pairings differ from the expected members")
	}
	if got := kids(t, w.b, aid); !slices.Equal(got, ownA) {
		t.Fatalf("B holds A's kids %v, want %v", got, ownA)
	}
	if got := kids(t, w.a, bid); !slices.Equal(got, ownB) {
		t.Fatalf("A holds B's kids %v, want %v", got, ownB)
	}
	// The imported keys carry no private half and never sign: each still
	// shares only its own.
	for _, in := range []*peers.Instance{w.a, w.b} {
		for _, k := range in.SigningKeys(t) {
			if strings.HasPrefix(k.Alias, "federated-token-") && (k.PrivateKey != "" || k.Passphrase != "") {
				t.Fatalf("%s holds a peer's key with a private half", in.Name)
			}
		}
	}
	if !slices.Equal(sharedKids(t, w.a), ownA) || !slices.Equal(sharedKids(t, w.b), ownB) {
		t.Fatal("an imported key is shared as the instance's own")
	}

	// A's token verifies on B only through a record that came from A.
	stray, delivered := issue(t, w.a), issue(t, w.a)
	if got := bearer(t, w.a, delivered); got != http.StatusOK {
		t.Fatalf("A's token on A: %d", got)
	}
	if got := bearer(t, w.b, delivered); got != http.StatusUnauthorized {
		t.Fatalf("A's token on B without its record: %d", got)
	}
	for _, tok := range []issued{stray, delivered} {
		rec, ok := w.a.Token(t, tok.ID)
		if !ok {
			t.Fatal("A holds no record of its token")
		}
		if tok == delivered {
			rec.Origin = aid
		}
		w.b.PutToken(t, rec)
	}
	if got := bearer(t, w.b, stray); got != http.StatusUnauthorized {
		t.Fatalf("A's token on B through a record of B's own: %d", got)
	}
	if got := bearer(t, w.b, delivered); got != http.StatusOK {
		t.Fatalf("A's token on B through A's record: %d", got)
	}

	// A rotation on A reaches B: the server re-shares at start, so A is
	// restarted after its keys rotate. The retired key stays valid.
	if err := w.a.Access(t).RotateTokenKeys(t.Context()); err != nil {
		t.Fatal(err)
	}
	rotated := sharedKids(t, w.a)
	if len(rotated) != len(ownA)+1 {
		t.Fatalf("A shares %v after a rotation", rotated)
	}
	c.Stop(0)
	c.Restart(0)
	eventually(t, w.b, "A's rotated keys", func() (bool, string) {
		got := kids(t, w.b, aid)
		return slices.Equal(got, rotated), strings.Join(got, ",")
	})
	if got := bearer(t, w.b, delivered); got != http.StatusOK {
		t.Fatalf("A's token on B after A's rotation: %d", got)
	}

	// Unpairing access-federation drops the keys on both sides; the
	// platform-federation trust stays.
	w.expect(w.b, http.MethodDelete, stPairing+"access-federation", `{"base_url":"`+w.a.URL+`"}`, http.StatusOK,
		`{"message":"Trust with service access-federation was canceled successfully"}`)
	if a, b := w.pairings(w.a, "access-federation"), w.pairings(w.b, "access-federation"); a != "[]" || b != "[]" {
		t.Fatal("access-federation pairings remain after unpairing")
	}
	if len(kids(t, w.a, bid))+len(kids(t, w.b, aid)) != 0 {
		t.Fatal("token keys remain after unpairing")
	}
	if got := bearer(t, w.b, delivered); got != http.StatusUnauthorized {
		t.Fatalf("A's token on B after the unpair: %d", got)
	}
	if got := w.pairings(w.a, "platform-federation"); got != baseURLs(w.b.URL) {
		t.Fatal("the platform-federation pairing went with access-federation's")
	}

	// No answer carried an instance's private keys.
	for _, in := range []*peers.Instance{w.a, w.b} {
		for _, k := range in.SigningKeys(t) {
			if k.PrivateKey == "" {
				continue
			}
			body := pemBody(k.PrivateKey)
			for _, answer := range w.answers {
				if strings.Contains(strings.ReplaceAll(answer, `\n`, ""), body) {
					t.Fatalf("an answer carries one of %s's private keys", in.Name)
				}
			}
		}
	}
}

// pemBody is the base64 body of a PEM block, on one line, as it would
// appear inside any JSON answer that carried it.
func pemBody(p string) string {
	var lines []string
	for l := range strings.SplitSeq(p, "\n") {
		if l != "" && !strings.HasPrefix(l, "-----") {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines, "")
}
