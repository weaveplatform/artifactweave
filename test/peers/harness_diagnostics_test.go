package peers_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/test/peers"
)

const (
	diagnosticCaseEnv    = "ARTIFACTWEAVE_PEERS_DIAGNOSTIC_CASE"
	diagnosticSecretsEnv = "ARTIFACTWEAVE_PEERS_DIAGNOSTIC_SECRETS"
	diagnosticSignature  = "synthetic-diagnostic-signature-canary"
	diagnosticPrivate    = "synthetic-diagnostic-private-key-canary"
	diagnosticExpected   = "synthetic-diagnostic-expected-body-canary"
)

type diagnosticCase struct {
	name, method, path, helper string
	status                     int
}

var diagnosticCases = []diagnosticCase{
	{"pairing_status", http.MethodPost, stPairing + "federated-repo/*", "world", http.StatusCreated},
	{"pairing_body", http.MethodPost, stPairing + "federated-repo/*", "world", http.StatusOK},
	{"shared_artifactory", http.MethodPost, stPairing + "federated-repo/*", "shared", http.StatusCreated},
	{"shared_access", http.MethodPost, stAccess + "federated-repo/*", "shared", http.StatusCreated},
	{"shared_peer", http.MethodGet, "/artifactweave/peer/observations", "shared", http.StatusCreated},
	{"issuer", http.MethodPost, stPairing + "federated-repo/*", "issuer", http.StatusCreated},
	{"redeemer", http.MethodPut, stPairing + "federated-repo/*", "redeemer", http.StatusCreated},
	{"receiver_issuer", http.MethodPost, stPairing + "federated-repo/r", "receiver_issuer", http.StatusCreated},
	{"receiver_redeemer", http.MethodPut, stPairing + "federated-repo/r", "receiver_redeemer", http.StatusCreated},
	{"public_body", http.MethodGet, "/artifactory/api/system/ping", "public", http.StatusOK},
	{"public_do", http.MethodGet, "/artifactory/api/system/ping", "public_do", http.StatusOK},
}

// TestAccPeersProtocolFailureDiagnostics exercises actual Fatalf publication in
// child scenarios. Captured output stays private even if redaction regresses.
func TestAccPeersProtocolFailureDiagnostics(t *testing.T) {
	t.Parallel()
	for _, tc := range diagnosticCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "secrets.json")
			cmd, collect, err := peers.TestCommand(t.Context(), "TestAccPeersProtocolDiagnosticFailure",
				diagnosticCaseEnv+"="+tc.name, diagnosticSecretsEnv+"="+path,
				peers.ProcessLogDirEnv+"="+filepath.Join(dir, "server-logs"))
			if err != nil {
				t.Fatal(err)
			}
			out, runErr := cmd.CombinedOutput()
			if err := collect(); err != nil {
				t.Fatalf("collect diagnostic child coverage: %v", err)
			}
			var exit *exec.ExitError
			if !errors.As(runErr, &exit) || exit.ExitCode() != 1 {
				t.Fatal("deliberately incorrect protocol assertion did not fail with exit status 1; child output withheld")
			}
			if !bytes.Contains(out, []byte("diagnostic fault armed: "+tc.name)) ||
				!bytes.Contains(out, []byte("--- FAIL: TestAccPeersProtocolDiagnosticFailure")) ||
				bytes.Contains(out, []byte("diagnostic fault unexpectedly returned")) {
				t.Fatal("child did not reach its deliberately incorrect assertion; child output withheld")
			}
			if !diagnosticFailureContext(out, tc) {
				t.Fatal("expected helper failure lost its method/member/status context; child output withheld")
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal("child did not record its private diagnostic canaries")
			}
			var secrets []string
			wantSecrets := 9
			if tc.helper == "redeemer" || tc.helper == "receiver_redeemer" {
				wantSecrets = 13
			}
			if json.Unmarshal(data, &secrets) != nil || len(secrets) != wantSecrets {
				t.Fatal("child diagnostic canary record is incomplete")
			}
			for _, secret := range secrets {
				if secret == "" || bytes.Contains(out, []byte(secret)) {
					t.Error("captured failure diagnostics disclose protocol material; values and child output withheld")
				}
			}
			if (tc.helper == "public" || tc.helper == "public_do") && !bytes.Contains(out, []byte("200 OK, want 201")) {
				t.Error("ordinary public response diagnostic lost its body; child output withheld")
			}
		})
	}
}

func diagnosticFailureContext(out []byte, tc diagnosticCase) bool {
	status := strconv.Itoa(tc.status)
	var before, after string
	switch tc.helper {
	case "issuer":
		before = "token from peer1: " + status + " "
		after = "token response from peer1 has unexpected status " + status + " or shape"
	case "redeemer":
		before = "redeem on peer2: " + status + " "
		after = "redeem on peer2 returned unexpected status " + status
	case "receiver_issuer":
		before = "receiver token: " + status + " "
		after = "receiver token response from peer1 has unexpected status " + status + " or shape"
	default:
		member := "peer1"
		if tc.helper == "receiver_redeemer" {
			member = "peer2"
		}
		prefix := tc.method + " " + tc.path + " on " + member + ": "
		before = prefix + status + " "
		after = prefix + "status " + status + ", want "
	}
	return bytes.Contains(out, []byte(before)) || bytes.Contains(out, []byte(after))
}

// TestAccPeersProtocolDiagnosticFailure only runs in the parent test's private
// subprocess. Faults change replies after real instance processes answer.
func TestAccPeersProtocolDiagnosticFailure(t *testing.T) {
	mode := os.Getenv(diagnosticCaseEnv)
	if mode == "" {
		return
	}
	for _, tc := range diagnosticCases {
		if tc.name == mode {
			runDiagnosticFailure(t, tc)
			return
		}
	}
	t.Fatal("unknown diagnostic child scenario")
}

func runDiagnosticFailure(t *testing.T, tc diagnosticCase) {
	t.Helper()
	count := 1
	if tc.helper == "redeemer" || tc.helper == "receiver_redeemer" {
		count = 2
	}
	c := peers.Start(t, peers.Options{Instances: count, Driver: peers.SQLite})
	a := c.Instances[0]
	w := &pairingWorld{t: t, a: a}
	path := stPairing + "federated-repo/*"
	if tc.helper == "receiver_issuer" || tc.helper == "receiver_redeemer" {
		path = stPairing + "federated-repo/r"
	}
	token := w.token(a, path)
	secrets := []string{
		token, token[strings.LastIndex(token, ".")+1:],
		diagnosticSignature, diagnosticPrivate, diagnosticExpected,
	}
	for _, in := range c.Instances {
		id := in.Identity(t)
		secrets = append(secrets,
			base64.StdEncoding.EncodeToString(id.PrivateKey), base64.RawURLEncoding.EncodeToString(id.PrivateKey),
			base64.StdEncoding.EncodeToString(id.PrivateKey.Seed()), base64.RawURLEncoding.EncodeToString(id.PrivateKey.Seed()),
		)
	}
	data, err := json.Marshal(secrets)
	if err != nil {
		t.Fatal("encode private diagnostic canary record")
	}
	if err := os.WriteFile(os.Getenv(diagnosticSecretsEnv), data, 0o600); err != nil {
		t.Fatal("write private diagnostic canary record")
	}
	if tc.helper != "public" && tc.helper != "public_do" {
		target := a
		if tc.helper == "redeemer" || tc.helper == "receiver_redeemer" {
			target = c.Instances[1]
		}
		faultDiagnosticResponse(t, target, tc, token)
	}
	t.Log("diagnostic fault armed: " + tc.name)
	switch tc.helper {
	case "world":
		want := ""
		if tc.name == "pairing_body" {
			want = diagnosticExpected
		}
		w.expect(a, tc.method, tc.path, "", http.StatusOK, want)
	case "shared":
		expect(t, a, tc.method, tc.path, "", http.StatusOK)
	case "issuer":
		pair(t, a, a)
	case "redeemer":
		pair(t, a, c.Instances[1])
	case "receiver_issuer":
		pairReceiver(t, a, a)
	case "receiver_redeemer":
		pairReceiver(t, a, c.Instances[1])
	case "public":
		expect(t, a, tc.method, tc.path, "", http.StatusCreated)
	case "public_do":
		do(t, a, tc.method, tc.path, "", http.StatusCreated)
	}
	t.Fatal("diagnostic fault unexpectedly returned without failing the assertion")
}

func faultDiagnosticResponse(t *testing.T, in *peers.Instance, tc diagnosticCase, token string) {
	t.Helper()
	target, err := url.Parse(in.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ModifyResponse = func(response *http.Response) error {
		if response.Request.Method != tc.method || response.Request.URL.Path != tc.path {
			return nil
		}
		if err := response.Body.Close(); err != nil {
			return fmt.Errorf("close diagnostic upstream reply: %w", err)
		}
		body, err := json.Marshal(map[string]string{
			"pairing_token": token, "signature": diagnosticSignature, "private_key": diagnosticPrivate,
		})
		if err != nil {
			return fmt.Errorf("encode diagnostic reply: %w", err)
		}
		response.StatusCode = tc.status
		response.Status = strconv.Itoa(tc.status) + " " + http.StatusText(tc.status)
		response.Body = io.NopCloser(bytes.NewReader(body))
		response.ContentLength = int64(len(body))
		response.Header.Set("Content-Length", strconv.Itoa(len(body)))
		response.Header.Set("Content-Type", "application/json")
		return nil
	}
	router := chi.NewRouter()
	router.Handle("/*", proxy)
	server := httptest.NewServer(router)
	original := in.URL
	in.URL = server.URL
	t.Cleanup(func() {
		in.URL = original
		server.Close()
	})
}
