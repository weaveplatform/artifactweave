package peers_test

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccDistributionKeyPropagationSQLite(t *testing.T) {
	t.Parallel()
	testDistributionKeyPropagation(t, peers.SQLite)
}

func TestAccDistributionKeyPropagationPostgres(t *testing.T) {
	t.Parallel()
	testDistributionKeyPropagation(t, peers.Postgres)
}

const (
	pgpKeys      = "/distribution/api/v1/keys/pgp"
	pgpPropagate = pgpKeys + "/propagate"
	trustedKeys  = "/artifactory/api/security/keys/trusted"
)

// signingKey is a generated Ed25519 OpenPGP pair, its private half locked
// with passphrase, and its fingerprint as the trusted key store shows it.
type signingKey struct {
	public, private, passphrase, fingerprint string
}

func newSigningKey(t *testing.T, passphrase string) signingKey {
	t.Helper()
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
	k := signingKey{passphrase: passphrase, fingerprint: hex.EncodeToString(e.PrimaryKey.Fingerprint)}
	k.public = armoured(openpgp.PublicKeyType, func(b *bytes.Buffer) error { return e.Serialize(b) })
	if err := e.EncryptPrivateKeys([]byte(passphrase), nil); err != nil {
		t.Fatal(err)
	}
	k.private = armoured(openpgp.PrivateKeyType, func(b *bytes.Buffer) error { return e.SerializePrivateWithoutSigning(b, nil) })
	return k
}

// uploadBody is a flat key upload of k under alias with extra flags.
func uploadBody(t *testing.T, alias string, k signingKey, extra map[string]any) string {
	t.Helper()
	m := map[string]any{"alias": alias, "public_key": k.public, "private_key": k.private, "passphrase": k.passphrase}
	for key, v := range extra {
		m[key] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// propagation is a propagation report.
type propagation struct {
	Report struct {
		Message string `json:"message"`
		Status  string `json:"status"`
		Details []struct {
			JPDID    string `json:"jpd_id"`
			Name     string `json:"name"`
			KeyAlias string `json:"key_alias"`
			Status   string `json:"status"`
		} `json:"details"`
	} `json:"report"`
}

func reportOf(t *testing.T, body string) propagation {
	t.Helper()
	var r propagation
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatalf("report %s: %v", body, err)
	}
	return r
}

// trusted is the edge's trusted keys: alias to fingerprints, one per row.
func trusted(t *testing.T, in *peers.Instance) map[string][]string {
	t.Helper()
	var list struct {
		Keys []struct {
			Alias       string `json:"alias"`
			Fingerprint string `json:"fingerprint"`
		} `json:"keys"`
	}
	body := expect(t, in, http.MethodGet, trustedKeys, "", http.StatusOK)
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatalf("trusted keys %s: %v", body, err)
	}
	out := map[string][]string{}
	for _, k := range list.Keys {
		out[k.Alias] = append(out[k.Alias], k.Fingerprint)
	}
	return out
}

// testDistributionKeyPropagation propagates a source's bundle signing keys
// to an edge paired for distribution (KEY-04, #2096). keys/pgp/propagate
// with an alias lands the key in the edge's trusted keys with the source
// key's fingerprint, and a repeat succeeds without a second row. With
// all=true, an alias the edge already holds for another key fails the
// edge, which keeps its key and takes none of that request's keys. An
// upload with propagate_to_edge_nodes propagates. With the edge cut off it
// is unreachable: the report says FAILURE, and an upload that requires
// propagation answers 400 and stores nothing. No answer or log line on either
// instance carries a private key or a passphrase.
func testDistributionKeyPropagation(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{
		Instances: 2, Driver: driver,
		Distribution: func(i int) map[string]any {
			if i == 1 {
				return edgeSettings("Lisbon")
			}
			return nil
		},
	})
	src, edge := c.Instances[0], c.Instances[1]
	edgeID := edge.Identity(t).InstanceID
	c.PairDistribution(0, 1)

	rb, taken, fresh, up := newSigningKey(t, "rb secret"), newSigningKey(t, "taken secret"),
		newSigningKey(t, "fresh secret"), newSigningKey(t, "up secret")
	var answers strings.Builder
	call := func(method, path, body string, want int) string {
		t.Helper()
		out := expect(t, src, method, path, body, want)
		answers.WriteString(out)
		return out
	}

	call(http.MethodPost, pgpKeys, uploadBody(t, "rb", rb, nil), http.StatusOK)
	r := reportOf(t, call(http.MethodPost, pgpPropagate+"?alias=rb", "", http.StatusOK))
	if r.Report.Status != "SUCCESS" || len(r.Report.Details) != 1 || r.Report.Details[0].JPDID != edgeID ||
		r.Report.Details[0].Name != "edge-pt" || r.Report.Details[0].KeyAlias != "rb" || r.Report.Details[0].Status != "SUCCESS" {
		t.Fatalf("propagate rb: %+v", r)
	}
	if got := trusted(t, edge)["rb"]; len(got) != 1 || got[0] != rb.fingerprint {
		t.Fatalf("edge trusts rb as %v, want %s", got, rb.fingerprint)
	}
	r = reportOf(t, call(http.MethodPost, pgpPropagate+"?all=true", "", http.StatusOK))
	if r.Report.Status != "SUCCESS" || len(trusted(t, edge)["rb"]) != 1 {
		t.Fatalf("repeat: %+v, edge %v", r, trusted(t, edge))
	}

	// The edge's own key under "taken": the source's push of its own
	// "taken" fails, and "fresh", sent with it, is not added either.
	other := newSigningKey(t, "")
	pinned, err := json.Marshal(map[string]string{"alias": "taken", "public_key": other.public})
	if err != nil {
		t.Fatal(err)
	}
	do(t, edge, http.MethodPost, trustedKeys, string(pinned), http.StatusCreated)
	call(http.MethodPost, pgpKeys, uploadBody(t, "taken", taken, nil), http.StatusOK)
	call(http.MethodPost, pgpKeys, uploadBody(t, "fresh", fresh, nil), http.StatusOK)
	r = reportOf(t, call(http.MethodPost, pgpPropagate+"?all=true&alias=rb", "", http.StatusOK))
	if r.Report.Status != "FAILURE" || len(r.Report.Details) != 3 || !strings.Contains(r.Report.Message, "edge-pt (conflict") {
		t.Fatalf("conflict: %+v", r)
	}
	held := trusted(t, edge)
	if got := held["taken"]; len(got) != 1 || got[0] != other.fingerprint || held["fresh"] != nil {
		t.Fatalf("edge after the conflict: %v", held)
	}

	r = reportOf(t, call(http.MethodPost, pgpKeys, uploadBody(t, "up", up, map[string]any{"propagate_to_edge_nodes": true}), http.StatusOK))
	if r.Report.Status != "SUCCESS" || len(trusted(t, edge)["up"]) != 1 {
		t.Fatalf("upload with propagation: %+v", r)
	}
	r = reportOf(t, call(http.MethodPost, pgpPropagate+"?alias=none", "", http.StatusOK))
	if r.Report.Status != "NO_GPG_KEY_TO_PROPAGATE" {
		t.Fatalf("unknown alias: %+v", r)
	}

	// The edge is cut off: unreachable within the peer client's attempts.
	c.Cut(0, 1)
	r = reportOf(t, call(http.MethodPost, pgpPropagate+"?alias=rb", "", http.StatusOK))
	if r.Report.Status != "FAILURE" || len(r.Report.Details) != 1 || r.Report.Details[0].Status != "FAILURE" ||
		r.Report.Message != "propagation failed on 1 of 1 edges: edge-pt (unreachable)" {
		t.Fatalf("cut edge: %+v", r)
	}
	required := uploadBody(t, "required", newSigningKey(t, "required secret"), map[string]any{
		"propagate_to_edge_nodes": true, "fail_on_propagation_failure": true,
	})
	out := call(http.MethodPost, pgpKeys, required, http.StatusBadRequest)
	if !strings.Contains(out, "unreachable") {
		t.Fatalf("required propagation: %s", out)
	}
	call(http.MethodGet, pgpKeys+"/required", "", http.StatusNotFound)
	c.Restore(0, 1)

	logs := ""
	for _, in := range c.Instances {
		b, err := os.ReadFile(in.LogPath())
		if err != nil {
			t.Fatal(err)
		}
		logs += string(b)
	}
	if !strings.Contains(logs, "propagate signing keys to an edge") {
		t.Fatal("the source logged no failed push; the log check would prove nothing")
	}
	for _, k := range []signingKey{rb, taken, fresh, up} {
		for _, secret := range []string{k.private, k.passphrase} {
			if strings.Contains(answers.String(), secret) {
				t.Fatalf("an answer carries %.30q", secret)
			}
			if strings.Contains(logs, secret) {
				t.Fatalf("a log line carries %.30q", secret)
			}
		}
	}
}
