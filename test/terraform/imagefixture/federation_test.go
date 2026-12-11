package main

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"
)

func saveProofFixture(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestUnitFederationFixtureRefusesIncompleteEvidence(t *testing.T) {
	work := t.TempDir()
	file := filepath.Join(work, "evidence.json")
	for _, doc := range []string{"", "[", "{}", `{"inputs":{}}`} {
		if doc != "" {
			saveProofFixture(t, file, doc)
		}
		if err := addFixtureInputs(work, file); err == nil {
			t.Fatalf("attested to incomplete inputs %q", doc)
		}
	}

	t.Setenv("P13_SERVER_LOG", filepath.Join(work, "runtime.log"))
	t.Setenv("TF_VAR_name_prefix", "test")
	if err := syncCalls(1); err == nil {
		t.Fatal("accepted absent runtime log")
	}
	var good strings.Builder
	for _, name := range packages {
		fmt.Fprintf(&good, `{"method":"POST","path":"/artifactory/api/federation/configSync/%s","status":200}`+"\n", repoKey(name))
	}
	for name, rows := range map[string]string{"missing": "", "duplicate": good.String() + good.String(), "status": strings.Replace(good.String(), ":200", ":500", 1), "unpaired": good.String() + `{"method":"POST","path":"/artifactory/api/federation/configSync/test-unpaired","status":200}`} {
		t.Run(name, func(t *testing.T) {
			saveProofFixture(t, os.Getenv("P13_SERVER_LOG"), rows)
			if err := syncCalls(1); err == nil {
				t.Fatal("accepted incomplete or inconsistent provider calls")
			}
		})
	}
	t.Setenv("P13_LEDGER", work)
	if err := recordFederationStep("deleted"); err == nil {
		t.Fatal("lost ledger write")
	}

	f := federationRun{}
	log, state := filepath.Join(work, "apply.log"), filepath.Join(work, "state")
	if err := f.unpaired(log, state); err == nil {
		t.Fatal("accepted absent provider log")
	}
	saveProofFixture(t, log, "generic provider failure")
	if err := f.unpaired(log, state); err == nil {
		t.Fatal("accepted an unrelated diagnostic")
	}
	saveProofFixture(
		t,
		log,
		`"status":400 Federated member 'https://unpaired.invalid/artifactory/test-unpaired' is not a paired peer: pair the instances for federated-repo/* first`,
	)
	if err := f.unpaired(log, state); err == nil {
		t.Fatal("accepted absent state listing")
	}
	saveProofFixture(t, state, "artifactory_federated_generic_repository.unpaired\n")
	if err := f.unpaired(log, state); err == nil {
		t.Fatal("accepted provider state after refused create")
	}
	saveProofFixture(t, state, "")
	if err := f.unpaired(log, state); err == nil {
		t.Fatal("accepted unpaired control with mismatched runtime calls")
	}
}

func TestUnitFederationFixtureChecksOwnedOrigins(t *testing.T) {
	work := t.TempDir()
	if err := federation(nil); err == nil {
		t.Fatal("accepted missing action")
	}
	t.Setenv("TERRAFORM_PEER_CERT", filepath.Join(work, "peer.pem"))
	t.Setenv("P13_MEMBERS_FILE", filepath.Join(work, "members"))
	if err := federation([]string{"deleted"}); err == nil {
		t.Fatal("accepted missing certificate")
	}
	if err := fixtureCertificate(work); err != nil {
		t.Fatal(err)
	}
	if err := fixtureCertificate(work); err == nil {
		t.Fatal("overwrote fixture certificate")
	}
	for _, origins := range []string{`[]`, `["http://127.0.0.1:1","https://127.0.0.1:2","https://127.0.0.1:3"]`, `["https://127.0.0.1:1","https://127.0.0.1:1","https://127.0.0.1:3"]`, `["https://127.0.0.1:1","https://other.invalid:2","https://127.0.0.1:3"]`} {
		t.Setenv("TERRAFORM_FIXTURE_ORIGINS", origins)
		if err := federation([]string{"deleted"}); err == nil {
			t.Fatal("accepted unusable fixture origins")
		}
	}
	const origins = `["https://127.0.0.1:1","https://127.0.0.1:2","https://127.0.0.1:3"]`
	t.Setenv("TERRAFORM_FIXTURE_ORIGINS", origins)
	for _, records := range []string{"", "[]", `[{}, {}, {}]`} {
		if records != "" {
			saveProofFixture(t, os.Getenv("P13_MEMBERS_FILE"), records)
		}
		if err := federation([]string{"deleted"}); err == nil {
			t.Fatal("accepted missing or unrelated members")
		}
	}
	var sites []string
	json.Unmarshal([]byte(origins), &sites)
	var members []member
	for _, site := range sites {
		members = append(members, member{site, "synthetic-access"})
	}
	raw, _ := json.Marshal(members)
	saveProofFixture(t, os.Getenv("P13_MEMBERS_FILE"), string(raw))
	if err := federation([]string{"check", "3"}); err == nil {
		t.Fatal("accepted unexpected revision")
	}
	t.Setenv("TF_VAR_access_token", "")
	if err := federation([]string{"setup", work}); err == nil {
		t.Fatal("accepted an empty provider access token")
	}
}

func TestUnitFederationVerifierRequiresCompleteResponses(t *testing.T) {
	work := t.TempDir()
	t.Setenv("TF_VAR_name_prefix", "test")
	t.Setenv("P13_LEDGER", filepath.Join(work, "ledger"))
	t.Setenv("P13_MEMBERS_FILE", filepath.Join(work, "members"))
	t.Setenv("TERRAFORM_PEER_CERT", filepath.Join(work, "peer.pem"))
	var code int
	var body string
	var path string
	var redirects int
	var requests atomic.Int32
	r := chi.NewRouter()
	r.HandleFunc("/*", func(w http.ResponseWriter, req *http.Request) {
		requests.Add(1)
		if req.URL.Path == "/redirected" {
			redirects++
		}
		if code == http.StatusFound {
			w.Header().Set("Location", "/redirected")
		}
		if req.URL.Path == path || path == "" {
			w.WriteHeader(code)
			io.WriteString(w, body)
			return
		}
		io.WriteString(w, `{}`)
	})
	var sites []string
	var members []member
	for range 3 {
		s := httptest.NewTLSServer(r)
		t.Cleanup(s.Close)
		sites = append(sites, s.URL)
		members = append(members, member{s.URL, "synthetic-access"})
		saveProofFixture(t, os.Getenv("TERRAFORM_PEER_CERT"), string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw})))
	}
	raw, _ := json.Marshal(sites)
	t.Setenv("TERRAFORM_FIXTURE_ORIGINS", string(raw))
	raw, _ = json.Marshal(members)
	saveProofFixture(t, os.Getenv("P13_MEMBERS_FILE"), string(raw))
	t.Setenv("TF_VAR_access_token", "synthetic-access")
	t.Run("untrusted member certificate", func(t *testing.T) {
		other := t.TempDir()
		if err := fixtureCertificate(other); err != nil {
			t.Fatal(err)
		}
		t.Setenv("TERRAFORM_PEER_CERT", filepath.Join(other, "peer.pem"))
		before := requests.Load()
		for _, action := range [][]string{{"setup", work}, {"check", "1"}, {"deleted"}} {
			err := federation(action)
			var untrusted x509.UnknownAuthorityError
			if !errors.As(err, &untrusted) {
				t.Fatalf("%s: expected an untrusted certificate, got %v", action[0], err)
			}
		}
		if requests.Load() != before {
			t.Fatal("sent an authenticated request to an untrusted member")
		}
		for _, path := range []string{os.Getenv("P13_LEDGER"), filepath.Join(work, "federation.auto.tfvars.json")} {
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s: expected no fixture output, got %v", filepath.Base(path), err)
			}
		}
	})
	for _, test := range []struct {
		name           string
		action         []string
		status         int
		path, response string
	}{
		{"redirect", []string{"deleted"}, 302, "", ""},
		{"retained repository", []string{"deleted"}, 200, "", `[{"key":"test-generic"}]`},
		{"failed read", []string{"check", "1"}, 500, "", ""},
		{"malformed repository", []string{"check", "1"}, 200, "", "["},
		{"disclosed field", []string{"check", "1"}, 200, "", `{"members":[{"accessToken":"x"}]}`},
		{"cannot set peer base", []string{"setup", work}, 400, "/artifactory/api/system/configuration", ""},
		{"cannot issue access token", []string{"setup", work}, 401, "/access/api/v1/tokens", ""},
		{"empty access token", []string{"setup", work}, 200, "/access/api/v1/tokens", `{}`},
		{"cannot issue pairing token", []string{"setup", work}, 200, "", `{"access_token":"separate-token"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			code, path, body = test.status, test.path, test.response
			if err := federation(test.action); err == nil {
				t.Fatal("accepted incomplete provider proof")
			}
			if redirects != 0 {
				t.Fatal("followed a redirect")
			}
			if _, err := os.Stat(os.Getenv("P13_LEDGER")); !os.IsNotExist(err) {
				t.Fatal("recorded a step after failed verification")
			}
		})
	}
}
