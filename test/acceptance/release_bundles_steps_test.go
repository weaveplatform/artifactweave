package acceptance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/cucumber/godog"
)

// registerReleaseBundles adds the steps release bundle signing needs: a
// generated bundle signing key, and comparisons with a kept value.
func (w *world) registerReleaseBundles(sc *godog.ScenarioContext) {
	sc.Step(`^I upload a generated GPG signing key "([^"]*)" locked with passphrase "([^"]*)" as admin$`,
		w.uploadSigningKey)
	sc.Step(`^the response header "([^"]*)" is the kept value "([^"]*)"$`, w.headerIsKept)
	sc.Step(`^the JSON field "([^"]*)" is the kept value "([^"]*)"$`, w.jsonFieldIsKept)
	// Registered from here and not from steps_test.go, whose bytes the client
	// recipes fingerprint: a step of these scenarios is no recipe's evidence.
	w.registerReleaseBundlesV2(sc)
}

// uploadSigningKey generates an RSA OpenPGP pair, as tools/gpgkey does,
// locks its private half with passphrase and uploads it through keys/pgp
// with that passphrase stored. Key material is generated per scenario: a
// committed private key would trip secret scanning.
func (w *world) uploadSigningKey(alias, passphrase string) error {
	e, err := openpgp.NewEntity("release bundles", "", "rb@example.invalid",
		&packet.Config{Algorithm: packet.PubKeyAlgoRSA, RSABits: 2048})
	if err != nil {
		return err
	}
	armoured := func(blockType string, serialize func(*bytes.Buffer) error) (string, error) {
		var raw, out bytes.Buffer
		if err := serialize(&raw); err != nil {
			return "", err
		}
		a, err := armor.Encode(&out, blockType, nil)
		if err != nil {
			return "", err
		}
		if _, err := a.Write(raw.Bytes()); err != nil {
			return "", err
		}
		if err := a.Close(); err != nil {
			return "", err
		}
		return out.String(), nil
	}
	public, err := armoured(openpgp.PublicKeyType, func(b *bytes.Buffer) error { return e.Serialize(b) })
	if err != nil {
		return err
	}
	if err := e.EncryptPrivateKeys([]byte(passphrase), nil); err != nil {
		return err
	}
	private, err := armoured(openpgp.PrivateKeyType, func(b *bytes.Buffer) error {
		return e.SerializePrivateWithoutSigning(b, nil)
	})
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]string{
		"alias": alias, "public_key": public, "private_key": private, "passphrase": passphrase,
	})
	if err != nil {
		return err
	}
	if err := w.send(http.MethodPost, "/distribution/api/v1/keys/pgp", string(body),
		func(r *http.Request) { r.SetBasicAuth("admin", testAdminPassword) }); err != nil {
		return err
	}
	return w.statusIs(http.StatusOK)
}

func (w *world) kept(name string) (string, error) {
	v, ok := w.vars[name]
	if !ok || v == "" {
		return "", fmt.Errorf("no value is kept as %q", name)
	}
	return v, nil
}

func (w *world) headerIsKept(header, name string) error {
	want, err := w.kept(name)
	if err != nil {
		return err
	}
	if got := w.header.Get(header); got != want {
		return fmt.Errorf("header %s is %q, want the kept %s %q", header, got, name, want)
	}
	return nil
}

func (w *world) jsonFieldIsKept(key, name string) error {
	want, err := w.kept(name)
	if err != nil {
		return err
	}
	return w.jsonFieldEquals(key, want)
}
