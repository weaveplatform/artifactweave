package releaseshttp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	fedapi "github.com/weaveplatform/artifactweave/internal/federation/api"
	distributiongen "github.com/weaveplatform/artifactweave/internal/platform/gen/distribution"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	bundlesigning "github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

// armouredKey is a generated Ed25519 OpenPGP pair, its private half locked
// with passphrase when one is given.
type armouredKey struct{ public, private string }

func newArmouredKey(t *testing.T, passphrase string) armouredKey {
	t.Helper()
	e, err := openpgp.NewEntity("rb", "", "rb@example.invalid", &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA})
	if err != nil {
		t.Fatal(err)
	}
	write := func(blockType string, serialize func(*bytes.Buffer) error) string {
		var out bytes.Buffer
		w, err := armor.Encode(&out, blockType, nil)
		if err != nil {
			t.Fatal(err)
		}
		var raw bytes.Buffer
		if err := serialize(&raw); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(raw.Bytes())
		_ = w.Close()
		return out.String()
	}
	public := write(openpgp.PublicKeyType, func(b *bytes.Buffer) error { return e.Serialize(b) })
	if passphrase != "" {
		if err := e.EncryptPrivateKeys([]byte(passphrase), nil); err != nil {
			t.Fatal(err)
		}
	}
	private := write(openpgp.PrivateKeyType, func(b *bytes.Buffer) error { return e.SerializePrivateWithoutSigning(b, nil) })
	return armouredKey{public: public, private: private}
}

func keysAPI(t *testing.T) DistributionAPI {
	t.Helper()
	return DistributionAPI{Keys: &bundlesigning.Keys{Store: accesstest.New(t).API().BundleSigningKeys}}
}

// secretScan collects every answer and error of the key operations and
// fails the test when one carries a private key, a passphrase or the
// private_key field.
type secretScan struct {
	t       *testing.T
	secrets []string
}

func (s *secretScan) check(res any, err error) {
	s.t.Helper()
	text := ""
	if err != nil {
		text = err.Error()
	}
	if res != nil {
		b, jerr := json.Marshal(res)
		if jerr != nil {
			s.t.Fatal(jerr)
		}
		text += string(b)
	}
	for _, secret := range append([]string{`"private_key"`, "PRIVATE KEY"}, s.secrets...) {
		if strings.Contains(text, secret) {
			s.t.Fatalf("an answer carries %.30q: %.200s", secret, text)
		}
	}
}

func wrappedBody(alias string, k armouredKey, passphrase string) *distributiongen.GpgKeyUpload {
	var b distributiongen.GpgKeyUpload
	raw, _ := json.Marshal(map[string]any{"key": map[string]string{
		"alias": alias, "public_key": k.public, "private_key": k.private, "passphrase": passphrase,
	}})
	_ = json.Unmarshal(raw, &b)
	return &b
}

func flatBody(alias string, k armouredKey, extra map[string]any) *distributiongen.GpgKeyUpload {
	m := map[string]any{"alias": alias, "public_key": k.public, "private_key": k.private}
	for key, v := range extra {
		m[key] = v
	}
	var b distributiongen.GpgKeyUpload
	raw, _ := json.Marshal(m)
	_ = json.Unmarshal(raw, &b)
	return &b
}

// TestUnitGpgKeysWithoutModule: a DistributionAPI without the key service,
// as a router without the module mounts, answers 501 for the six key
// operations.
func TestUnitGpgKeysWithoutModule(t *testing.T) {
	var s DistributionAPI
	ctx := as(t.Context(), admin)
	_, err := s.GetGpgSigningKey(ctx, distributiongen.GetGpgSigningKeyRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = s.SetGpgSigningKey(ctx, distributiongen.SetGpgSigningKeyRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = s.GetAllGpgKeyAliases(ctx, distributiongen.GetAllGpgKeyAliasesRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = s.GetGpgPublicKeyByAlias(ctx, distributiongen.GetGpgPublicKeyByAliasRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = s.UpdateGpgKeyAlias(ctx, distributiongen.UpdateGpgKeyAliasRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = s.DeleteGpgKeyByAlias(ctx, distributiongen.DeleteGpgKeyByAliasRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
	_, err = s.UploadAndPropagateGpgSigningKeysForDistribution(ctx,
		distributiongen.UploadAndPropagateGpgSigningKeysForDistributionRequestObject{})
	wantStatus(t, err, http.StatusNotImplemented)
}

// TestUnitGpgKeysAdminOnly: every key operation answers 401 without a user
// or to anonymous and 403 to a user who is not an administrator, before the
// store is read.
func TestUnitGpgKeysAdminOnly(t *testing.T) {
	s := keysAPI(t)
	for _, tc := range []struct {
		ctx  context.Context
		want int
	}{
		{t.Context(), http.StatusUnauthorized},
		{as(t.Context(), anonymous), http.StatusUnauthorized},
		{as(t.Context(), user), http.StatusForbidden},
	} {
		_, err := s.GetGpgSigningKey(tc.ctx, distributiongen.GetGpgSigningKeyRequestObject{})
		wantStatus(t, err, tc.want)
		_, err = s.SetGpgSigningKey(tc.ctx, distributiongen.SetGpgSigningKeyRequestObject{Body: &distributiongen.GpgKeyUpload{}})
		wantStatus(t, err, tc.want)
		_, err = s.GetAllGpgKeyAliases(tc.ctx, distributiongen.GetAllGpgKeyAliasesRequestObject{})
		wantStatus(t, err, tc.want)
		_, err = s.GetGpgPublicKeyByAlias(tc.ctx, distributiongen.GetGpgPublicKeyByAliasRequestObject{Alias: "a"})
		wantStatus(t, err, tc.want)
		_, err = s.UpdateGpgKeyAlias(tc.ctx, distributiongen.UpdateGpgKeyAliasRequestObject{Alias: "a"})
		wantStatus(t, err, tc.want)
		_, err = s.DeleteGpgKeyByAlias(tc.ctx, distributiongen.DeleteGpgKeyByAliasRequestObject{Alias: "a"})
		wantStatus(t, err, tc.want)
		_, err = s.UploadAndPropagateGpgSigningKeysForDistribution(tc.ctx,
			distributiongen.UploadAndPropagateGpgSigningKeysForDistributionRequestObject{})
		wantStatus(t, err, tc.want)
	}
}

// edgePush is one edge that takes every push, recording the keys it got.
type edgePush struct{ got []fedapi.PublicKey }

func (e *edgePush) Edges(context.Context) ([]fedapi.DistributionPeer, error) {
	return []fedapi.DistributionPeer{{InstanceID: "jfrt@edge", SiteName: "edge-pt", EdgeRole: true}}, nil
}

func (e *edgePush) Edge(context.Context, string) (fedapi.DistributionPeer, error) {
	return fedapi.DistributionPeer{}, nil
}

func (e *edgePush) Self(context.Context) (fedapi.DistributionPeer, error) {
	return fedapi.DistributionPeer{}, nil
}

func (e *edgePush) Push(_ context.Context, _ string, keys []fedapi.PublicKey) error {
	e.got = append(e.got, keys...)
	return nil
}

// TestUnitGpgKeysPropagate: keys/pgp/propagate answers the report for one
// alias, for all=true, and NO_GPG_KEY_TO_PROPAGATE for an unknown alias or
// none; only the public half reaches the edge, and no answer carries a
// private key or passphrase.
func TestUnitGpgKeysPropagate(t *testing.T) {
	store := accesstest.New(t).API().BundleSigningKeys
	edge := &edgePush{}
	s := DistributionAPI{Keys: &bundlesigning.Keys{Store: store, Propagator: bundlesigning.EdgePropagator{
		Keys: store, Edges: edge, Push: edge,
	}}}
	ctx := as(t.Context(), admin)
	one, two := newArmouredKey(t, "first secret"), newArmouredKey(t, "")
	scan := &secretScan{t: t, secrets: []string{one.private, two.private, "first secret"}}
	for _, b := range []*distributiongen.GpgKeyUpload{wrappedBody("one", one, "first secret"), flatBody("two", two, nil)} {
		_, err := s.SetGpgSigningKey(ctx, distributiongen.SetGpgSigningKeyRequestObject{Body: b})
		if err != nil {
			t.Fatal(err)
		}
	}
	propagate := func(params distributiongen.UploadAndPropagateGpgSigningKeysForDistributionParams) string {
		t.Helper()
		res, err := s.UploadAndPropagateGpgSigningKeysForDistribution(ctx,
			distributiongen.UploadAndPropagateGpgSigningKeysForDistributionRequestObject{Params: params})
		scan.check(res, err)
		if err != nil {
			t.Fatal(err)
		}
		return mustJSON(t, res)
	}
	detail := func(alias string) string {
		return `{"jpd_id":"jfrt@edge","key_alias":"` + alias + `","name":"edge-pt","status":"SUCCESS"}`
	}
	if got, want := propagate(distributiongen.UploadAndPropagateGpgSigningKeysForDistributionParams{Alias: httpkit.PtrTo("one")}),
		`{"report":{"details":[`+detail("one")+`],"status":"SUCCESS"}}`; got != want {
		t.Fatalf("alias = %s, want %s", got, want)
	}
	if got, want := propagate(distributiongen.UploadAndPropagateGpgSigningKeysForDistributionParams{
		Alias: httpkit.PtrTo("none"), All: httpkit.PtrTo(true),
	}), `{"report":{"details":[`+detail("one")+`,`+detail("two")+`],"status":"SUCCESS"}}`; got != want {
		t.Fatalf("all = %s, want %s", got, want)
	}
	noKey := `{"report":{"message":"no signing key matched","status":"NO_GPG_KEY_TO_PROPAGATE"}}`
	if got := propagate(distributiongen.UploadAndPropagateGpgSigningKeysForDistributionParams{Alias: httpkit.PtrTo("none")}); got != noKey {
		t.Fatalf("unknown alias = %s", got)
	}
	if got := propagate(distributiongen.UploadAndPropagateGpgSigningKeysForDistributionParams{}); got != noKey {
		t.Fatalf("no alias = %s", got)
	}
	sent, _ := json.Marshal(edge.got)
	if len(edge.got) != 3 || !strings.Contains(string(sent), "PUBLIC KEY") {
		t.Fatalf("pushed %d keys", len(edge.got))
	}
	(&secretScan{t: t, secrets: scan.secrets}).check(edge.got, nil)

	broken := DistributionAPI{Keys: &bundlesigning.Keys{Store: &brokenList{BundleSigningKeys: store}}}
	var noted error
	_, err := broken.UploadAndPropagateGpgSigningKeysForDistribution(httpkit.WithCause(ctx, &noted),
		distributiongen.UploadAndPropagateGpgSigningKeysForDistributionRequestObject{
			Params: distributiongen.UploadAndPropagateGpgSigningKeysForDistributionParams{All: httpkit.PtrTo(true)},
		})
	wantStatus(t, err, http.StatusInternalServerError)
}

// TestUnitGpgKeys: an administrator uploads keys in the wrapped and the
// flat form (200, PROPAGATION_NOT_REQUESTED), the first becoming the
// default and set_as_default moving it; reads, the alias list, rename and
// delete answer as the spec says, and refusals answer 400 or 404. No
// answer or error carries a private key or a passphrase.
func TestUnitGpgKeys(t *testing.T) {
	s := keysAPI(t)
	ctx := as(t.Context(), admin)
	one := newArmouredKey(t, "first secret")
	two := newArmouredKey(t, "")
	scan := &secretScan{t: t, secrets: []string{one.private, two.private, "first secret", "wrong secret"}}

	res, err := s.GetGpgSigningKey(ctx, distributiongen.GetGpgSigningKeyRequestObject{})
	scan.check(res, err)
	wantStatus(t, err, http.StatusNotFound)

	up, err := s.SetGpgSigningKey(ctx, distributiongen.SetGpgSigningKeyRequestObject{Body: wrappedBody("one", one, "first secret")})
	scan.check(up, err)
	wantReport(t, up, `{"report":{"status":"PROPAGATION_NOT_REQUESTED"}}`)
	up, err = s.SetGpgSigningKey(ctx, distributiongen.SetGpgSigningKeyRequestObject{Body: flatBody("two", two, nil)})
	scan.check(up, err)
	wantReport(t, up, `{"report":{"status":"PROPAGATION_NOT_REQUESTED"}}`)

	res, err = s.GetGpgSigningKey(ctx, distributiongen.GetGpgSigningKeyRequestObject{})
	scan.check(res, err)
	if got := res.(distributiongen.GetGpgSigningKey200JSONResponse); got.Alias != "one" || got.PublicKey != one.public ||
		!*got.Default {
		t.Fatalf("default = %+v", got)
	}

	for name, body := range map[string]*distributiongen.GpgKeyUpload{
		"vault_data": func() *distributiongen.GpgKeyUpload {
			var b distributiongen.GpgKeyUpload
			_ = json.Unmarshal([]byte(`{"key":{"alias":"v","vault_data":{"vault_id":"hashicorp"}}}`), &b)
			return &b
		}(),
		"mismatched pair":  flatBody("mixed", armouredKey{public: one.public, private: two.private}, nil),
		"wrong passphrase": wrappedBody("locked", one, "wrong secret"),
		"missing alias":    flatBody("", two, nil),
		"missing key":      {Alias: httpkit.PtrTo("bare")},
		"taken alias":      flatBody("two", two, nil),
		"required propagation": flatBody("prop", two, map[string]any{
			"propagate_to_edge_nodes": true, "fail_on_propagation_failure": true,
		}),
	} {
		t.Run(name, func(t *testing.T) {
			up, err := s.SetGpgSigningKey(ctx, distributiongen.SetGpgSigningKeyRequestObject{Body: body})
			(&secretScan{t: t, secrets: scan.secrets}).check(up, err)
			wantStatus(t, err, http.StatusBadRequest)
		})
	}

	up, err = s.SetGpgSigningKey(ctx, distributiongen.SetGpgSigningKeyRequestObject{Body: flatBody("three", two, map[string]any{
		"set_as_default": true, "propagate_to_edge_nodes": true,
	})})
	scan.check(up, err)
	wantReport(t, up, `{"report":{"message":"there is no edge to propagate to","status":"FAILURE"}}`)

	list, err := s.GetAllGpgKeyAliases(ctx, distributiongen.GetAllGpgKeyAliasesRequestObject{})
	scan.check(list, err)
	if got := mustJSON(t, list); got !=
		`[{"alias":"one","default":false,"passphrase":true},{"alias":"three","default":true,"passphrase":false},`+
			`{"alias":"two","default":false,"passphrase":false}]` {
		t.Fatalf("aliases = %s", got)
	}

	byAlias, err := s.GetGpgPublicKeyByAlias(ctx, distributiongen.GetGpgPublicKeyByAliasRequestObject{Alias: "one"})
	scan.check(byAlias, err)
	if got := byAlias.(distributiongen.GetGpgPublicKeyByAlias200JSONResponse); got.PublicKey != one.public || *got.Default {
		t.Fatalf("one = %+v", got)
	}
	byAlias, err = s.GetGpgPublicKeyByAlias(ctx, distributiongen.GetGpgPublicKeyByAliasRequestObject{Alias: "none"})
	scan.check(byAlias, err)
	wantStatus(t, err, http.StatusNotFound)

	// alias wins over new_alias; new_alias serves alone.
	renamed, err := s.UpdateGpgKeyAlias(ctx, distributiongen.UpdateGpgKeyAliasRequestObject{
		Alias: "three", Body: &distributiongen.UpdateGpgKeyAliasJSONRequestBody{
			Alias: httpkit.PtrTo("default-key"), NewAlias: httpkit.PtrTo("ignored"),
		},
	})
	scan.check(renamed, err)
	if got := renamed.(distributiongen.UpdateGpgKeyAlias200JSONResponse); got.Alias != "default-key" ||
		got.PublicKey != two.public || !*got.Default {
		t.Fatalf("renamed = %+v", got)
	}
	renamed, err = s.UpdateGpgKeyAlias(ctx, distributiongen.UpdateGpgKeyAliasRequestObject{
		Alias: "one", Body: &distributiongen.UpdateGpgKeyAliasJSONRequestBody{NewAlias: httpkit.PtrTo("first")},
	})
	scan.check(renamed, err)
	if got := renamed.(distributiongen.UpdateGpgKeyAlias200JSONResponse); got.Alias != "first" || *got.Default {
		t.Fatalf("renamed = %+v", got)
	}
	for _, tc := range []struct {
		alias string
		body  *distributiongen.UpdateGpgKeyAliasJSONRequestBody
		want  int
	}{
		{"first", &distributiongen.UpdateGpgKeyAliasJSONRequestBody{}, http.StatusBadRequest},
		{"first", nil, http.StatusBadRequest},
		{"first", &distributiongen.UpdateGpgKeyAliasJSONRequestBody{Alias: httpkit.PtrTo("two")}, http.StatusBadRequest},
		{"none", &distributiongen.UpdateGpgKeyAliasJSONRequestBody{Alias: httpkit.PtrTo("x")}, http.StatusNotFound},
	} {
		res, err := s.UpdateGpgKeyAlias(ctx, distributiongen.UpdateGpgKeyAliasRequestObject{Alias: tc.alias, Body: tc.body})
		scan.check(res, err)
		wantStatus(t, err, tc.want)
	}

	del, err := s.DeleteGpgKeyByAlias(ctx, distributiongen.DeleteGpgKeyByAliasRequestObject{Alias: "default-key"})
	scan.check(del, err)
	if _, ok := del.(distributiongen.DeleteGpgKeyByAlias200Response); !ok {
		t.Fatalf("delete = %T, %v", del, err)
	}
	del, err = s.DeleteGpgKeyByAlias(ctx, distributiongen.DeleteGpgKeyByAliasRequestObject{Alias: "default-key"})
	scan.check(del, err)
	wantStatus(t, err, http.StatusNotFound)
	// Deleting the default leaves none.
	res, err = s.GetGpgSigningKey(ctx, distributiongen.GetGpgSigningKeyRequestObject{})
	scan.check(res, err)
	wantStatus(t, err, http.StatusNotFound)
}

// brokenList is a key store whose List fails.
type brokenList struct{ accessapi.BundleSigningKeys }

func (brokenList) List(context.Context) ([]accessapi.BundleSigningKey, error) {
	return nil, errors.New("open /var/lib/artifactweave/db: no space")
}

// TestUnitGpgKeysStoreFailure: a store failure answers 500 for the list,
// and its cause reaches only the access log.
func TestUnitGpgKeysStoreFailure(t *testing.T) {
	kit := accesstest.New(t)
	store := &brokenList{BundleSigningKeys: kit.API().BundleSigningKeys}
	s := DistributionAPI{Keys: &bundlesigning.Keys{Store: store}}
	var noted error
	ctx := httpkit.WithCause(as(t.Context(), admin), &noted)
	_, err := s.GetAllGpgKeyAliases(ctx, distributiongen.GetAllGpgKeyAliasesRequestObject{})
	wantStatus(t, err, http.StatusInternalServerError)
	if noted == nil || strings.Contains(err.Error(), noted.Error()) {
		t.Fatalf("cause %v in %v", noted, err)
	}
}

// TestUnitPropagationReportAnswer: a report's details answer with their
// fields, and an empty message is left out.
func TestUnitPropagationReportAnswer(t *testing.T) {
	got := mustJSON(t, reportOf(bundlesigning.Report{
		Status:  bundlesigning.StatusPartialSuccess,
		Details: []bundlesigning.ReportDetail{{JPDID: "j1", Name: "edge-1", KeyAlias: "k", Status: "FAILURE"}},
	}))
	if got != `{"report":{"details":[{"jpd_id":"j1","key_alias":"k","name":"edge-1","status":"FAILURE"}],"status":"PARTIAL_SUCCESS"}}` {
		t.Fatalf("report = %s", got)
	}
}

func wantReport(t *testing.T, res distributiongen.SetGpgSigningKeyResponseObject, want string) {
	t.Helper()
	if got := mustJSON(t, res); got != want {
		t.Fatalf("report = %s, want %s", got, want)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
