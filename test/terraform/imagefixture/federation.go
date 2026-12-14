package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/test/peertls"
)

// addFixtureInputs extends the existing sanitized P13 provenance with the Go
// sources that supplied its verified transport and member observations.
func addFixtureInputs(root, path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var evidence map[string]json.RawMessage
	if err := json.Unmarshal(raw, &evidence); err != nil {
		return err
	}
	var inputs map[string]string
	if err := json.Unmarshal(evidence["inputs"], &inputs); err != nil || inputs == nil {
		return errors.New("missing federation evidence inputs")
	}
	for _, name := range []string{"test/peertls/certificate.go", "test/terraform/imagefixture/main.go", "test/terraform/imagefixture/https.go", "test/terraform/imagefixture/federation.go"} {
		src, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			return err
		}
		inputs[name] = fmt.Sprintf("%x", sha256.Sum256(src))
	}
	evidence["inputs"], err = json.Marshal(inputs)
	if err != nil {
		return err
	}
	raw, err = json.MarshalIndent(evidence, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o600)
}

var packages = strings.Fields(
	"alpine ansible bower cargo chef cocoapods composer conan conda cran debian docker docker_v2 gems generic gitlfs go gradle helm helmoci huggingfaceml ivy maven npm nuget oci opkg puppet pypi releasebundles rpm sbt swift terraform_module terraform_provider vagrant",
)

type member struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}
type federationRun struct {
	client  *http.Client
	origins []string
	members []member
}

func federation(args []string) error {
	if len(args) == 0 {
		return errors.New("missing federation action")
	}
	roots, err := peertls.LoadRoots(os.Getenv("TERRAFORM_PEER_CERT"))
	if err != nil {
		return err
	}
	f := federationRun{
		client: &http.Client{
			Timeout:       30 * time.Second,
			Transport:     &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	defer f.client.CloseIdleConnections()
	if err := json.Unmarshal([]byte(os.Getenv("TERRAFORM_FIXTURE_ORIGINS")), &f.origins); err != nil || len(f.origins) != 3 {
		return errors.New("expected three owned origins")
	}
	seen := map[string]bool{}
	for _, origin := range f.origins {
		u, err := url.Parse(origin)
		if err != nil || u.Scheme != "https" || u.Hostname() != "127.0.0.1" || u.Port() == "" || origin != "https://"+net.JoinHostPort("127.0.0.1", u.Port()) || seen[origin] {
			return errors.New("expected distinct HTTPS loopback origins")
		}
		seen[origin] = true
	}
	if args[0] == "setup" && len(args) == 2 {
		return f.setup(args[1])
	}
	raw, err := os.ReadFile(os.Getenv("P13_MEMBERS_FILE"))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &f.members); err != nil || len(f.members) != 3 {
		return errors.New("invalid members record")
	}
	for i, m := range f.members {
		if m.URL != f.origins[i] || m.Token == "" {
			return errors.New("member does not match fixture")
		}
	}
	switch args[0] {
	case "check":
		if len(args) == 2 {
			revision, err := strconv.Atoi(args[1])
			if err == nil && (revision == 1 || revision == 2) {
				return f.check(revision)
			}
		}
	case "deleted":
		if err := f.absent(packages); err != nil {
			return err
		}
		return recordFederationStep("deleted")
	case "unpaired":
		if len(args) == 3 {
			return f.unpaired(args[1], args[2])
		}
	}
	return errors.New("invalid federation action")
}

func (f *federationRun) call(m member, method, path, body, contentType string) (int, []byte, error) {
	req, err := http.NewRequest(method, m.URL+path, strings.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	if m.Token == "" {
		req.SetBasicAuth("admin", "terraform-admin")
	} else {
		req.Header.Set("Authorization", "Bearer "+m.Token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, raw, err
}

func (f *federationRun) ok(m member, method, path, body, contentType string, out any) error {
	status, raw, err := f.call(m, method, path, body, contentType)
	if err != nil {
		return err
	}
	if status != 200 {
		return fmt.Errorf("%s %s: status %d", method, path, status)
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func (f *federationRun) setup(dir string) error {
	tokens := map[string]string{}
	for i, origin := range f.origins {
		m := member{URL: origin}
		if i == 0 {
			m.Token = os.Getenv("TF_VAR_access_token")
		} else {
			var body struct {
				Token string `json:"access_token"`
			}
			if err := f.ok(m, "POST", "/access/api/v1/tokens", `{"scope":"applied-permissions/admin","expires_in":3600}`, "application/json", &body); err != nil {
				return err
			}
			m.Token = body.Token
		}
		if m.Token == "" {
			return errors.New("empty fixture access token")
		}
		if err := f.ok(m, "PATCH", "/artifactory/api/system/configuration", "federatedRepoUrlBase: "+origin+"\n", "application/yaml", nil); err != nil {
			return err
		}
		tokens[origin] = m.Token
		f.members = append(f.members, m)
	}
	const pair = "/artifactory/api/v1/service_trust/pairing/federated-repo/*"
	for i, issuer := range f.members {
		for _, redeemer := range f.members[i+1:] {
			var token struct {
				Token string `json:"pairing_token"`
			}
			if err := f.ok(issuer, "POST", pair, "", "", &token); err != nil {
				return err
			}
			if token.Token == "" {
				return errors.New("empty pairing token")
			}
			payload, err := json.Marshal(token)
			if err != nil {
				return err
			}
			if err := f.ok(redeemer, "PUT", pair, string(payload), "application/json", nil); err != nil {
				return err
			}
		}
	}
	records, err := json.Marshal(f.members)
	if err != nil {
		return err
	}
	if err = writeExclusive(os.Getenv("P13_MEMBERS_FILE"), records); err != nil {
		return err
	}
	vars, err := json.Marshal(map[string]any{"member_urls": f.origins, "member_access_tokens": tokens})
	if err != nil {
		return err
	}
	return writeExclusive(filepath.Join(dir, "federation.auto.tfvars.json"), vars)
}

func repoKey(name string) string {
	suffix := strings.ReplaceAll(name, "_", "-")
	if name == "releasebundles" {
		suffix = "release-bundles-v2"
	}
	return os.Getenv("TF_VAR_name_prefix") + "-" + suffix
}

func (f *federationRun) matches(raw []byte, name string, revision int) (bool, error) {
	var row struct {
		Class       string `json:"rclass"`
		Package     string `json:"packageType"`
		Terraform   string `json:"terraformType"`
		Description string
		Members     []map[string]any
	}
	if err := json.Unmarshal(raw, &row); err != nil {
		return false, err
	}
	targets := map[string]bool{}
	for _, m := range f.members {
		if bytes.Contains(raw, []byte(m.Token)) {
			return false, errors.New("member token in repository JSON")
		}
		targets[m.URL+"/artifactory/"+repoKey(name)] = true
	}
	for _, m := range row.Members {
		if _, ok := m["access_token"]; ok {
			return false, errors.New("access_token in member")
		}
		if _, ok := m["accessToken"]; ok {
			return false, errors.New("accessToken in member")
		}
	}
	want := name
	kind := ""
	if name == "docker_v2" {
		want = "docker"
	}
	if suffix, ok := strings.CutPrefix(name, "terraform_"); ok {
		want = "terraform"
		kind = strings.ToUpper(suffix)
	}
	if row.Class != "federated" || row.Package != want || (kind != "" && row.Terraform != kind) || len(row.Members) != 3 ||
		row.Description != fmt.Sprintf("Three-member federation revision %d", revision) {
		return false, nil
	}
	for _, m := range row.Members {
		address, _ := m["url"].(string)
		if !targets[address] || (m["enabled"] != true && m["enabled"] != "true") {
			return false, nil
		}
		delete(targets, address)
	}
	return len(targets) == 0, nil
}

func (f *federationRun) check(revision int) error {
	type read struct {
		site member
		name string
	}
	var pending []read
	for _, m := range f.members {
		for _, name := range packages {
			pending = append(pending, read{m, name})
		}
	}
	deadline := time.Now().Add(90 * time.Second)
	for len(pending) > 0 && time.Now().Before(deadline) {
		next := pending[:0]
		for _, p := range pending {
			code, raw, err := f.call(p.site, "GET", "/artifactory/api/repositories/"+repoKey(p.name), "", "")
			if err != nil {
				return err
			}
			if code == 200 {
				ok, err := f.matches(raw, p.name, revision)
				if err != nil {
					return err
				}
				if ok {
					continue
				}
			} else if code != 400 && code != 404 {
				return fmt.Errorf("read %s: status %d", repoKey(p.name), code)
			}
			next = append(next, p)
		}
		pending = next
		if len(pending) > 0 {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if len(pending) != 0 {
		return fmt.Errorf("%d member readbacks did not converge", len(pending))
	}
	if err := syncCalls(revision); err != nil {
		return err
	}
	return recordFederationStep("read-" + strconv.Itoa(revision))
}

// Only the verifier that observed each member may attest to its read or deletion.
func recordFederationStep(step string) error {
	file, err := os.OpenFile(os.Getenv("P13_LEDGER"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	var ledger bytes.Buffer
	for _, name := range packages {
		if err := json.NewEncoder(&ledger).Encode(map[string]string{"resource": "artifactory_federated_" + name + "_repository", "step": step}); err != nil {
			return errors.Join(err, file.Close())
		}
	}
	_, err = file.Write(ledger.Bytes())
	return errors.Join(err, file.Close())
}

func syncCalls(revision int) error {
	log, err := os.ReadFile(os.Getenv("P13_SERVER_LOG"))
	if err != nil {
		return err
	}
	counts := map[string]int{}
	for line := range bytes.SplitSeq(log, []byte("\n")) {
		var e struct {
			Method, Path string
			Status       int
		}
		if json.Unmarshal(line, &e) != nil || e.Method != "POST" {
			continue
		}
		key, ok := strings.CutPrefix(e.Path, "/artifactory/api/federation/configSync/")
		if !ok {
			continue
		}
		if e.Status != 200 {
			return fmt.Errorf("configSync for %s returned %d", key, e.Status)
		}
		counts[key]++
	}
	for _, p := range packages {
		if counts[repoKey(p)] != revision {
			return fmt.Errorf("expected %d configSync calls for %s", revision, repoKey(p))
		}
	}
	if counts[repoKey("unpaired")] != 0 {
		return errors.New("unpaired create reached configSync")
	}
	return nil
}

func (f *federationRun) absent(names []string) error {
	for _, m := range f.members {
		var remaining []struct{ Key string }
		if err := f.ok(m, "GET", "/artifactory/api/repositories", "", "", &remaining); err != nil {
			return err
		}
		for _, p := range names {
			if slices.ContainsFunc(remaining, func(item struct{ Key string }) bool { return item.Key == repoKey(p) }) {
				return fmt.Errorf("member retained %s", repoKey(p))
			}
		}
	}
	return nil
}

func (f *federationRun) unpaired(log, state string) error {
	raw, err := os.ReadFile(log)
	if err != nil {
		return err
	}
	msg := strings.Join(strings.Fields(string(raw)), " ")
	if !strings.Contains(
		msg,
		"Federated member 'https://unpaired.invalid/artifactory/"+repoKey("unpaired")+"' is not a paired peer: pair the instances for federated-repo/* first",
	) ||
		!regexp.MustCompile(`"status"\s*:\s*400`).MatchString(msg) {
		return errors.New("missing unpaired member 400")
	}
	raw, err = os.ReadFile(state)
	if err != nil {
		return err
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		if strings.HasPrefix(line, "artifactory_federated_generic_repository.unpaired") {
			return errors.New("failed create wrote provider state")
		}
	}
	if err := f.absent([]string{"unpaired"}); err != nil {
		return err
	}
	if err := syncCalls(2); err != nil {
		return err
	}
	return writeExclusive(os.Getenv("P13_UNPAIRED_RESULT"), []byte(`{"plan":"accepted","apply_status":400,"state_written":false,"config_sync_called":false}`))
}
