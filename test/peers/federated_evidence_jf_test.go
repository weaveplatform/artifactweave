package peers_test

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/test/clienttest"
	"github.com/weaveplatform/artifactweave/test/peers"
)

// TestAccFederatedEvidenceJFrogCLI: the pinned jf attaches evidence to a
// file on one member of a federated repository and reads and verifies it on
// the other, on SQLite and on PostgreSQL. The second member holds the
// document and decides for itself: it does not trust the key, so it lists
// the evidence as not verified, and the CLI verifies the document there
// with the public key file (#2785, LIFE-03).
func TestAccFederatedEvidenceJFrogCLI(t *testing.T) {
	t.Parallel()
	if os.Getenv("ARTIFACTWEAVE_JF_BIN") == "" {
		if os.Getenv("CI") != "" || os.Getenv("ARTIFACTWEAVE_REQUIRE_DOCKER") == "1" {
			t.Fatal("required peer client prerequisite missing: ARTIFACTWEAVE_JF_BIN")
		}
		t.Skip("set ARTIFACTWEAVE_JF_BIN to the pinned jf to run this scenario")
	}
	for _, driver := range []peers.Driver{peers.SQLite, peers.Postgres} {
		t.Run(string(driver), func(t *testing.T) { testFederatedEvidenceJFrogCLI(t, driver) })
	}
}

// listedByJF is what jf evd get writes about a file, as far as the
// scenario reads it.
type listedByJF struct {
	Result struct {
		Evidence []struct {
			PredicateType string `json:"predicateType"`
			Verified      bool   `json:"verified"`
			CreatedBy     string `json:"createdBy"`
		} `json:"evidence"`
	} `json:"result"`
}

func testFederatedEvidenceJFrogCLI(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{Instances: 2, Driver: driver})
	all := c.Instances
	a, b := all[0], all[1]
	pair(t, a, b)
	federate(t, all, "evd-jf", "generic")

	const (
		subject       = "evd-jf/app/app.txt"
		content       = "the application"
		alias         = "evidence-signer"
		predicateType = "https://example.test/approval/v1"
		passed        = "Verification passed for 1 out of 1 evidence"
	)
	dir, home := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Every evd command refuses a server configured with a password, so
	// each member is configured with a token of its own administrator.
	var secrets []string
	jf := func(args ...string) (string, error) {
		t.Helper()
		out, err := clienttest.JF(t.Context(), dir, home, "", nil, args).CombinedOutput()
		text := string(out)
		for _, s := range secrets {
			text = strings.ReplaceAll(text, s, "[redacted]")
		}
		if err != nil {
			if _, refused := err.(*exec.ExitError); !refused {
				t.Fatalf("jf %s did not run: %v\n%s", args[0], err, text)
			}
		}
		return text, err
	}
	// what names the command in a failure: its arguments can hold a token.
	succeeds := func(what string, args ...string) string {
		t.Helper()
		out, err := jf(args...)
		if err != nil {
			t.Fatalf("jf %s: %v\n%s", what, err, out)
		}
		return out
	}
	serverID := map[*peers.Instance]string{a: "first", b: "second"}
	for _, in := range all {
		_, token := in.MintFor(t, peers.AdminUser)
		secrets = append(secrets, token)
		succeeds("config add "+serverID[in], "config", "add", serverID[in], "--url="+in.HTTPURL,
			"--artifactory-url="+in.HTTPURL+"/artifactory", "--access-token="+token, "--interactive=false")
	}

	// The CLI only warns when the upload of the public key fails, so the
	// first member is asked whether it trusts the key. The second is not
	// given it.
	keys := filepath.Join(dir, "keys")
	succeeds("evd generate-key-pair", "evd", "generate-key-pair", "--server-id=first", "--key-alias="+alias,
		"--upload-public-key=true", "--key-file-path="+keys, "--key-file-name=evidence")
	for in, trusts := range map[*peers.Instance]bool{a: true, b: false} {
		status, body := in.Do(t, http.MethodGet, trustedKeysPath, "")
		if status != http.StatusOK || strings.Contains(body, alias) != trusts {
			t.Fatalf("%s trusts %s: want %t, answered %d %s", in.Name, alias, trusts, status, body)
		}
	}

	do(t, a, http.MethodPut, "/artifactory/"+subject, content, http.StatusCreated)
	predicate := filepath.Join(dir, "predicate.json")
	if err := os.WriteFile(predicate, []byte(`{"decision": "approved"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	succeeds("evd create", "evd", "create", "--server-id=first", "--predicate="+predicate, "--predicate-type="+predicateType,
		"--subject-repo-path="+subject, "--key="+filepath.Join(keys, "evidence.key"), "--key-alias="+alias)

	created := evidenceAt(t, a, evidenceSubjects+subject)
	if len(created) != 1 || !created[0].Verified || created[0].SigningKey.Alias != alias || created[0].CreatedBy != peers.AdminUser {
		t.Fatalf("the evidence jf created on %s: %+v", a.Name, created)
	}
	awaitFile(t, all, subject, content)
	awaitEvidence(t, all, evidenceSubjects+subject, created[0])

	listed := func(in *peers.Instance) listedByJF {
		t.Helper()
		file := filepath.Join(dir, serverID[in]+".json")
		succeeds("evd get on "+in.Name, "evd", "get", "--server-id="+serverID[in], "--subject-repo-path="+subject,
			"--format=json", "--output="+file)
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var out listedByJF
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("jf evd get on %s wrote %s: %v", in.Name, raw, err)
		}
		return out
	}
	for in, verified := range map[*peers.Instance]bool{a: true, b: false} {
		got := listed(in).Result.Evidence
		if len(got) != 1 || got[0].Verified != verified || got[0].PredicateType != predicateType || got[0].CreatedBy != peers.AdminUser {
			t.Errorf("jf evd get on %s: %+v, want one record of %s by %s, verified %t", in.Name, got, predicateType, peers.AdminUser, verified)
		}
	}

	// The CLI checks the signature itself, so the key file passes on both
	// members; the server's own key is at hand only where it is trusted.
	public := filepath.Join(keys, "evidence.pub")
	for _, in := range all {
		out := succeeds("evd verify on "+in.Name, "evd", "verify", "--server-id="+serverID[in], "--subject-repo-path="+subject,
			"--public-keys="+public)
		if !strings.Contains(out, passed) {
			t.Errorf("jf evd verify with the key file on %s:\n%s", in.Name, out)
		}
	}
	if out := succeeds("evd verify on "+a.Name+" with its key", "evd", "verify", "--server-id=first",
		"--subject-repo-path="+subject, "--use-artifactory-keys"); !strings.Contains(out, passed) {
		t.Errorf("jf evd verify with the trusted key of %s:\n%s", a.Name, out)
	}
	out, err := jf("evd", "verify", "--server-id=second", "--subject-repo-path="+subject, "--use-artifactory-keys")
	if err == nil || strings.Contains(out, passed) {
		t.Errorf("jf evd verify on %s, which does not trust the key, passed:\n%s", b.Name, out)
	}
}
