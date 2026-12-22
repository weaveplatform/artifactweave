package acceptance

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/cucumber/godog"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
)

// registerCrowd binds crowd.feature's steps (CRWD-02, #2634): the Crowd
// model QUA-01 provides, started in the test process, trusted by the
// server through SSL_CERT_FILE, and the JFrog CLI signing in as a Crowd
// user with --user and --password.
func (w *world) registerCrowd(sc *godog.ScenarioContext) {
	sc.Step(`^the Crowd model has user "([^"]*)" with password "([^"]*)" in group "([^"]*)"$`, w.crowdUser)
	sc.Step(`^the server trusts the Crowd model$`, w.trustCrowd)
	sc.Step(`^Crowd is enabled at the model for application "([^"]*)" with password "([^"]*)"$`, w.enableCrowd)
	sc.Step(`^I add the jf server "([^"]*)" with user "([^"]*)" and password "([^"]*)"$`, w.addJFServer)
	sc.Step(`^I download "([^"]*)" with jf from server "([^"]*)"$`, w.jfDownload)
	sc.Step(`^the downloaded file "([^"]*)" holds "([^"]*)"$`, w.downloadedHolds)
	sc.Step(`^the Crowd fixture repository holds "([^/"]+)/([^"]+)"$`, w.crowdRepository)
	sc.Step(`^the Crowd model is down$`, func() error { return w.crowdFault(accesstest.CrowdDown) })
	sc.Step(`^I add the jf server "([^"]*)" with an administrator access token$`, w.addJFServerToken)
	sc.Step(`^the Crowd user "([^"]*)" with password "([^"]*)" approves npm web login on the password form$`, w.crowdNPMLogin)
}

func (w *world) crowd() (*accesstest.Crowd, error) {
	if w.idp.crowd == nil {
		return nil, errors.New("no Crowd model is running")
	}
	return w.idp.crowd, nil
}

func (w *world) crowdUser(name, password, group string) error {
	m, err := w.crowd()
	if err != nil {
		return err
	}
	m.AddUser(name, password, name+"@crowd.example.test", true, group)
	return nil
}

// trustCrowd adds the model's CA to the server's trust; it must run before
// the registry starts.
func (w *world) trustCrowd() error {
	m, err := w.crowd()
	if err != nil {
		return err
	}
	ca := filepath.Join(w.t.TempDir(), "crowd-ca.pem")
	if err := os.WriteFile(ca, m.CAPEM(), 0o600); err != nil {
		return err
	}
	w.env = append(w.env, "SSL_CERT_FILE="+ca)
	return nil
}

// enableCrowd writes the internal password switch on first, so the
// scenario's administrator keeps the Basic password the other steps use,
// and then enables Crowd at the model (which leaves a written switch
// alone).
func (w *world) enableCrowd(app, password string) error {
	m, err := w.crowd()
	if err != nil {
		return err
	}
	if err := w.backendRequest("PUT", "/access/api/v1/config/security/authentication/basic_authentication_enabled",
		`{"enabled":true}`, 200); err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{
		"enable_integration": true, "server_url": m.URL(), "application_name": app, "password": password,
		"auto_user_creation": true,
	})
	if err != nil {
		return err
	}
	return w.backendRequest("PUT", "/access/api/v1/crowd", string(body), 200)
}

// crowdRepository creates a generic local repository holding one file, a
// local group crowd-readers (the name the model sends) and a permission
// letting that group read the repository.
func (w *world) crowdRepository(key, path string) error {
	for _, r := range []struct {
		method, path, body string
		status             int
	}{
		{"PUT", "/artifactory/api/repositories/" + key, `{"rclass":"local","packageType":"generic"}`, 200},
		{"PUT", "/artifactory/api/security/groups/crowd-readers", `{"name":"crowd-readers"}`, 201},
		{"PUT", "/artifactory/api/v2/security/permissions/crowd-read", `{"name":"crowd-read","repo":{"repositories":["` + key +
			`"],"include-patterns":["**"],"actions":{"groups":{"crowd-readers":["read"]}}}}`, 200},
		{"PUT", "/artifactory/" + key + "/" + path, "hello from crowd", 201},
	} {
		if err := w.backendRequest(r.method, r.path, r.body, r.status); err != nil {
			return err
		}
	}
	return nil
}

func (w *world) crowdFault(f accesstest.CrowdFault) error {
	m, err := w.crowd()
	if err != nil {
		return err
	}
	m.Fault(f)
	return nil
}

func (w *world) addJFServer(id, user, password string) error {
	// {url} already ends in /artifactory. --enc-password=false: jf would
	// otherwise fetch an encrypted password before storing the
	// configuration, and fail the step for a wrong or unverifiable password
	// that the download should refuse. --basic-auth-only: without it jf
	// trades the password for a refreshable token on first use, and the
	// scenario would no longer prove each request signs in through Crowd.
	if err := w.runJF(fmt.Sprintf(
		"c add %s --artifactory-url {url}/ --user %s --password %s --enc-password=false --basic-auth-only --interactive=false",
		id, user, password)); err != nil {
		return err
	}
	return w.commandSucceeds()
}

func (w *world) addJFServerToken(id string) error {
	if err := w.backendRequest("POST", "/access/api/v1/tokens", `{"expires_in":3600}`, 200); err != nil {
		return err
	}
	var token struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(w.body, &token); err != nil {
		return err
	}
	if err := w.runJF(fmt.Sprintf("c add %s --artifactory-url {url}/ --access-token %s --interactive=false",
		id, token.AccessToken)); err != nil {
		return err
	}
	return w.commandSucceeds()
}

func (w *world) jfDownload(path, id string) error {
	// runJF works in w.dir, which is empty until filesDir creates it; jf
	// would otherwise write out/ into the test process's directory, where
	// downloadedHolds never looks.
	if _, err := w.filesDir(); err != nil {
		return err
	}
	return w.runJF(fmt.Sprintf("rt dl %s out/ --flat --server-id %s --fail-no-op", path, id))
}

func (w *world) downloadedHolds(name, want string) error {
	dir, err := w.filesDir()
	if err != nil {
		return err
	}
	got, err := os.ReadFile(filepath.Join(dir, "out", name))
	if err != nil {
		return fmt.Errorf("%w; jf output:\n%s", err, w.body)
	}
	if strings.TrimSpace(string(got)) != want {
		return fmt.Errorf("downloaded %q, want %q", got, want)
	}
	return nil
}

// crowdNPMLogin runs the native fixture's npm web login, approving on the
// password form as the Crowd user, and checks npm whoami answers that user.
func (w *world) crowdNPMLogin(user, password string) error {
	if w.nativeLogin == nil {
		return errors.New("native browser approval is not running")
	}
	w.nativeLogin.user, w.nativeLogin.password = user, password
	return w.nativeNPMLogin("npm")
}
