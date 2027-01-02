package access_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/test/server/support"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

func TestAccProjectRepositoryBindingsSharesAndRecreation(t *testing.T) {
	projectRepositoryBindings(t, inmem.New())
}

func projectRepositoryHandler(t *testing.T, db harness.Store) http.Handler {
	t.Helper()
	auth, tokens := support.Authenticator(t, db, authn.Options{Groups: db.Groups()})
	return New(Config{Store: db, Auth: auth, Tokens: tokens, PasswordHash: testHash})
}

func projectRepositoryBindings(t *testing.T, db harness.Store) {
	t.Helper()
	support.Seed(t, db)
	h := projectRepositoryHandler(t, db)
	for _, key := range []string{"alpha", "beta"} {
		projectRequest(t, h, "POST", "", "admin", `{"project_key":"`+key+`","display_name":"`+key+`"}`, 201)
	}
	artifact := func(method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		headers := basic("admin", "pw")
		if body != "" {
			headers["Content-Type"] = "application/json"
		}
		rec := do(t, h, method, "/artifactory/api/repositories"+path, headers, body)
		wantStatus(t, rec, status)
		return rec
	}
	// Older repository configurations can exist without an Access binding.
	// Removing one must still commit its canonical deletion on every store.
	const legacy = "legacy-unbound"
	if err := db.Repos().Create(t.Context(), *repo.Defaults(&repo.Config{Key: legacy, Class: repo.Local})); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Projects().Assignment(t.Context(), legacy); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("legacy fixture unexpectedly has an Access binding: %v", err)
	}
	artifact("DELETE", "/"+legacy, "", 200)
	artifact("GET", "/"+legacy, "", 404)
	if _, err := db.Repos().Get(t.Context(), legacy); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("legacy repository deletion did not commit: %v", err)
	}
	const key = "existing-arbitrary-key"
	artifact("PUT", "/"+key, `{"rclass":"local","packageType":"generic"}`, 200)
	attach := "/_/attach/repositories/" + key
	status := "/_/repositories/" + key
	share := "/_/share/repositories/" + key
	projectRequest(t, h, "PUT", attach+"/alpha", "admin", "", 204)
	configuration := decodeObject(t, artifact("GET", "/"+key, "", 200).Body.String())
	if configuration["projectKey"] != "alpha" || configuration["environments"].([]any)[0] != "DEV" {
		t.Fatalf("attach 204 did not synchronously publish target configuration: %+v", configuration)
	}
	projectRequest(t, h, "PUT", attach+"/beta", "admin", "", 400)
	projectRequest(t, h, "PUT", attach+"/beta?force=true", "admin", "", 204)
	configuration = decodeObject(t, artifact("GET", "/"+key, "", 200).Body.String())
	if configuration["projectKey"] != "beta" {
		t.Fatal("force attach answered 204 with the wrong owner")
	}
	artifact("POST", "/"+key, `{"environments":["missing"]}`, 400)
	configuration = decodeObject(t, artifact("GET", "/"+key, "", 200).Body.String())
	if configuration["projectKey"] != "beta" || configuration["environments"].([]any)[0] != "DEV" {
		t.Fatalf("invalid environment changed canonical binding: %+v", configuration)
	}
	projectRequest(t, h, "PUT", share+"/alpha?readOnly=true", "admin", "", 204)
	projectRequest(t, h, "PUT", share+"?readOnly=true", "admin", "", 204)
	projectRequest(t, h, "DELETE", attach, "admin", "", 204)
	a := decodeObject(t, projectRequest(t, h, "GET", status, "admin", "", 200).Body.String())
	if _, assigned := a["assigned_to"]; assigned || a["shared_read_only"] != true || a["shared_with_all_projects"] != true || len(a["shared_with_projects"].([]any)) != 1 {
		t.Fatalf("detach did not preserve standard shares: %+v", a)
	}
	configuration = decodeObject(t, artifact("GET", "/"+key, "", 200).Body.String())
	if owner, ok := configuration["projectKey"]; ok && owner != "" {
		t.Fatalf("detach left an owner in the repository API: %+v", configuration)
	}
	projectRequest(t, h, "DELETE", share, "admin", "", 204)
	a = decodeObject(t, projectRequest(t, h, "GET", status, "admin", "", 200).Body.String())
	if a["shared_with_all_projects"] != false || len(a["shared_with_projects"].([]any)) != 1 {
		t.Fatal("unshare-all removed the individual target")
	}
	// The repository lifecycle must remove shares, not let a new configuration
	// at the same public key inherit the old consumer grants.
	artifact("DELETE", "/"+key, "", 200)
	artifact("PUT", "/"+key, `{"rclass":"local","packageType":"generic"}`, 200)
	a = decodeObject(t, projectRequest(t, h, "GET", status, "admin", "", 200).Body.String())
	if len(a["shared_with_projects"].([]any)) != 0 || a["shared_with_all_projects"] != false {
		t.Fatalf("recreated repository inherited obsolete sharing: %+v", a)
	}
	// A repository of no project holds global environments. The status
	// shows them, an attach keeps them, and a detach keeps them and drops
	// the project's own, which name nothing outside the project.
	const staged = "staged-outside"
	environments := func(step string, want ...any) {
		t.Helper()
		a := decodeObject(t, projectRequest(t, h, "GET", "/_/repositories/"+staged, "admin", "", 200).Body.String())
		configuration := decodeObject(t, artifact("GET", "/"+staged, "", 200).Body.String())
		if got, _ := a["environments"].([]any); !reflect.DeepEqual(got, want) && (len(got) != 0 || len(want) != 0) {
			t.Fatalf("%s: the status has the environments %v, want %v", step, a["environments"], want)
		}
		if got, _ := configuration["environments"].([]any); !reflect.DeepEqual(got, want) && (len(got) != 0 || len(want) != 0) {
			t.Fatalf("%s: the repository has the environments %v, want %v", step, configuration["environments"], want)
		}
	}
	artifact("PUT", "/"+staged, `{"rclass":"local","packageType":"generic"}`, 200)
	environments("created without any")
	artifact("POST", "/"+staged, `{"environments":["PROD","DEV"]}`, 200)
	environments("given two", "PROD", "DEV")
	artifact("POST", "/"+staged, `{"environments":["alpha-own"]}`, 400)
	environments("refused a name that is not global", "PROD", "DEV")
	projectRequest(t, h, "PUT", "/_/attach/repositories/"+staged+"/alpha", "admin", "", 204)
	environments("attached", "PROD", "DEV")
	projectRequest(t, h, "POST", "/alpha/environments", "admin", `{"name":"alpha-own"}`, 201)
	artifact("POST", "/"+staged, `{"environments":["alpha-own","PROD"]}`, 200)
	environments("given the project's own", "alpha-own", "PROD")
	// Moved by force, it keeps the global ones and loses alpha's own; with
	// none left it takes DEV.
	projectRequest(t, h, "PUT", "/_/attach/repositories/"+staged+"/beta", "admin", "", 400)
	environments("refused without force", "alpha-own", "PROD")
	projectRequest(t, h, "PUT", "/_/attach/repositories/"+staged+"/beta?force=true", "admin", "", 204)
	environments("moved to beta", "PROD")
	projectRequest(t, h, "PUT", "/_/attach/repositories/"+staged+"/alpha?force=true", "admin", "", 204)
	artifact("POST", "/"+staged, `{"environments":["alpha-own"]}`, 200)
	projectRequest(t, h, "PUT", "/_/attach/repositories/"+staged+"/beta?force=true", "admin", "", 204)
	environments("moved to beta with alpha's own alone", "DEV")
	projectRequest(t, h, "PUT", "/_/attach/repositories/"+staged+"/alpha?force=true", "admin", "", 204)
	artifact("POST", "/"+staged, `{"environments":["alpha-own","PROD"]}`, 200)
	environments("back in alpha", "alpha-own", "PROD")
	projectRequest(t, h, "DELETE", "/_/attach/repositories/"+staged, "admin", "", 204)
	environments("detached", "PROD")
	artifact("DELETE", "/"+staged, "", 200)
	projectRequest(t, h, "PUT", attach+"/missing", "admin", "", 404)
	projectRequest(t, h, "GET", "/_/repositories/missing", "admin", "", 404)
	artifact("PUT", "/wrong-prefix", `{"rclass":"local","packageType":"generic","projectKey":"alpha"}`, 400)
	artifact("PUT", "/alpha-new", `{"rclass":"local","packageType":"generic","projectKey":"alpha"}`, 200)
	a = decodeObject(t, projectRequest(t, h, "GET", "/_/repositories/alpha-new", "admin", "", 200).Body.String())
	if a["assigned_to"] != "alpha" {
		t.Fatal("direct project repository creation omitted its Access binding")
	}
	projectRepositoryBatchRollback(t, db, h)
	projectRepositoryRemovalRollback(t, db, h)
}

type bindingRemovalStore struct {
	harness.Store
	operation string
}

func (s bindingRemovalStore) Projects() accesstest.ProjectStore {
	return bindingRemovalProjects{ProjectStore: s.Store.Projects(), operation: s.operation}
}

type bindingRemovalProjects struct {
	accesstest.ProjectStore
	operation string
}

func (p bindingRemovalProjects) Assignment(ctx context.Context, key string) (accesstest.RepositoryAssignment, error) {
	if p.operation == "read" {
		return accesstest.RepositoryAssignment{}, errors.New("injected binding read failure")
	}
	return p.ProjectStore.Assignment(ctx, key)
}

func (p bindingRemovalProjects) DeleteAssignment(ctx context.Context, key string) error {
	if err := p.ProjectStore.DeleteAssignment(ctx, key); err != nil {
		return err
	}
	return errors.New("injected binding removal failure")
}

func projectRepositoryRemovalRollback(t *testing.T, db harness.Store, h http.Handler) {
	t.Helper()
	const key = "binding-removal-failure"
	const path = "/artifactory/api/repositories/" + key
	wantStatus(t, do(t, h, "PUT", path, jsonAs(basic("admin", "pw")), `{"rclass":"local","packageType":"generic"}`), 200)
	projectRequest(t, h, "PUT", "/_/share/repositories/"+key+"/alpha?readOnly=true", "admin", "", 204)
	before, err := db.Projects().Assignment(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	authority, err := db.Projects().SharingAuthority(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	for _, operation := range []string{"read", "delete"} {
		failing := projectRepositoryHandler(t, bindingRemovalStore{Store: db, operation: operation})
		wantStatus(t, do(t, failing, "DELETE", path, basic("admin", "pw"), ""), 500)
		wantStatus(t, do(t, h, "GET", path, basic("admin", "pw"), ""), 200)
		stored, err := db.Projects().Assignment(t.Context(), key)
		if err != nil || !reflect.DeepEqual(stored, before) {
			t.Fatalf("binding %s failure changed ownership or shares: before=%+v after=%+v error=%v", operation, before, stored, err)
		}
		storedAuthority, err := db.Projects().SharingAuthority(t.Context(), key)
		if err != nil || storedAuthority != authority {
			t.Fatalf("binding %s failure changed sharing authority: before=%+v after=%+v error=%v", operation, authority, storedAuthority, err)
		}
	}
	wantStatus(t, do(t, h, "DELETE", path, basic("admin", "pw"), ""), 200)
	wantStatus(t, do(t, h, "GET", path, basic("admin", "pw"), ""), 404)
}

type bindingFailureStore struct{ harness.Store }

func (s bindingFailureStore) Projects() accesstest.ProjectStore {
	return bindingFailureProjects{s.Store.Projects()}
}

type bindingFailureProjects struct{ accesstest.ProjectStore }

func (s bindingFailureProjects) PutAssignment(ctx context.Context, a accesstest.RepositoryAssignment) error {
	if err := s.ProjectStore.PutAssignment(ctx, a); err != nil {
		return err
	}
	if a.RepoKey == "alpha-batch-second" {
		return errors.New("injected binding publication failure")
	}
	return nil
}

func projectRepositoryBatchRollback(t *testing.T, db harness.Store, h http.Handler) {
	t.Helper()
	failing := projectRepositoryHandler(t, bindingFailureStore{db})
	const batch = "/artifactory/api/v2/repositories/batch"
	const first = "alpha-batch-first"
	const second = "alpha-batch-second"
	bindings := map[string]accesstest.RepositoryAssignment{}
	authorities := map[string]accesstest.SharingAuthority{}
	body := `[{"key":"` + first + `","rclass":"local","packageType":"generic","projectKey":"alpha"},{"key":"` + second + `","rclass":"local","packageType":"generic","projectKey":"alpha"}]`
	wantStatus(t, do(t, failing, "PUT", batch, jsonAs(basic("admin", "pw")), body), 500)
	for _, key := range []string{first, second} {
		wantStatus(t, do(t, h, "GET", "/artifactory/api/repositories/"+key, basic("admin", "pw"), ""), 404)
		projectRequest(t, h, "GET", "/_/repositories/"+key, "admin", "", 404)
		if _, err := db.Projects().Assignment(t.Context(), key); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("failed batch create left an assignment for %s: %v", key, err)
		}
		wantStatus(t, do(t, h, "PUT", "/artifactory/api/repositories/"+key, jsonAs(basic("admin", "pw")), `{"rclass":"local","packageType":"generic","projectKey":"alpha"}`), 200)
		binding, err := db.Projects().Assignment(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		bindings[key] = binding
		authority, err := db.Projects().SharingAuthority(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		authorities[key] = authority
	}
	update := `[{"key":"` + first + `","projectKey":"beta"},{"key":"` + second + `","projectKey":"beta"}]`
	wantStatus(t, do(t, failing, "POST", batch, jsonAs(basic("admin", "pw")), update), 500)
	for _, key := range []string{first, second} {
		configuration := decodeObject(t, do(t, h, "GET", "/artifactory/api/repositories/"+key, basic("admin", "pw"), "").Body.String())
		assignment := decodeObject(t, projectRequest(t, h, "GET", "/_/repositories/"+key, "admin", "", 200).Body.String())
		if configuration["projectKey"] != "alpha" || assignment["assigned_to"] != "alpha" {
			t.Fatalf("failed batch update split canonical ownership: configuration=%+v assignment=%+v", configuration, assignment)
		}
		stored, err := db.Projects().Assignment(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(stored, bindings[key]) {
			t.Fatalf("failed batch update changed the stored Access binding for %s: before=%+v after=%+v", key, bindings[key], stored)
		}
		authority, err := db.Projects().SharingAuthority(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		if authority != authorities[key] {
			t.Fatalf("failed batch update changed the sharing revision for %s", key)
		}
	}
}

func TestAccProjectRepositoryBindingSQLRoutes(t *testing.T) {
	projectRepositorySQL(t, projectRepositoryBindings)
}

func TestAccProjectRepositorySharesUseCurrentConsumerRole(t *testing.T) {
	var db *inmem.Store
	h := tokenFixture(t, func(c *Config) { db = c.Store.(*inmem.Store) })
	if err := db.Users().Create(t.Context(), accesstest.User{Name: "consumer", PasswordHash: cheapHash}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"alpha", "beta"} {
		projectRequest(t, h, "POST", "", "admin", `{"project_key":"`+key+`","display_name":"`+key+`"}`, 201)
	}
	projectRequest(t, h, "PUT", "/alpha/users/consumer", "admin", `{"roles":["Developer"]}`, 200)
	putRepo := do(t, h, "PUT", "/artifactory/api/repositories/shared-content", jsonAs(basic("admin", "pw")), `{"rclass":"local","packageType":"generic"}`)
	wantStatus(t, putRepo, 200)
	projectRequest(t, h, "PUT", "/_/attach/repositories/shared-content/beta", "admin", "", 204)
	request := func(method, path, actor, body string, want int) {
		t.Helper()
		wantStatus(t, do(t, h, method, "/artifactory/shared-content/"+path, basic(actor, "pw"), body), want)
	}
	request("PUT", "initial.txt", "admin", "initial", 201)
	const share = "/_/share/repositories/shared-content"
	projectRequest(t, h, "PUT", share+"/alpha?readOnly=true", "admin", "", 204)
	request("GET", "initial.txt", "consumer", "", 200)
	request("PUT", "read-only.txt", "consumer", "denied", 403)
	// 7.174.0 refuses a repeated target, whatever its mode, so a mode change
	// is an unshare followed by a new share.
	projectRequest(t, h, "PUT", share+"/alpha?readOnly=false", "admin", "", 409)
	request("PUT", "still-read-only.txt", "consumer", "denied", 403)
	projectRequest(t, h, "DELETE", share+"/alpha", "admin", "", 204)
	projectRequest(t, h, "PUT", share+"/alpha?mode=read_write", "admin", "", 204)
	request("PUT", "writable.txt", "consumer", "accepted", 201)
	projectRequest(t, h, "DELETE", share+"/alpha", "admin", "", 204)
	request("GET", "initial.txt", "consumer", "", 403)
	projectRequest(t, h, "PUT", share+"?readOnly=true", "admin", "", 204)
	request("GET", "initial.txt", "consumer", "", 200)
	request("PUT", "all-read-only.txt", "consumer", "denied", 403)
	projectRequest(t, h, "DELETE", share, "admin", "", 204)
	request("GET", "initial.txt", "consumer", "", 403)
}

// TestAccProjectRepositorySharingModes holds the 7.174.0 sharing contract:
// sharerepositorywithtargetproject.md, sharerepositorywithallprojects.md and
// getprojectrepositorystatus.md. Every refused share leaves the stored shares
// as they were.
func TestAccProjectRepositorySharingModes(t *testing.T) {
	h := tokenFixture(t)
	for _, key := range []string{"alpha", "beta"} {
		projectRequest(t, h, "POST", "", "admin", `{"project_key":"`+key+`","display_name":"`+key+`"}`, 201)
	}
	for _, key := range []string{"modes-target", "modes-all"} {
		wantStatus(t, do(t, h, "PUT", "/artifactory/api/repositories/"+key, jsonAs(basic("admin", "pw")), `{"rclass":"local","packageType":"generic"}`), 200)
	}
	const share = "/_/share/repositories/"
	status := func(key string) map[string]any {
		t.Helper()
		return decodeObject(t, projectRequest(t, h, "GET", "/_/repositories/"+key, "admin", "", 200).Body.String())
	}
	mode := func(key, want string, readOnly bool) {
		t.Helper()
		if a := status(key); a["share_permissions"] != want || a["shared_read_only"] != readOnly {
			t.Fatalf("%s status: want share_permissions %s, shared_read_only %t: %+v", key, want, readOnly, a)
		}
	}
	mode("modes-target", "READ_WRITE", false)

	// mode is case-insensitive, wins over readOnly, and must agree with it.
	for _, query := range []string{"?mode=FULL_ACCESS", "?mode=READ_WRITE&readOnly=true", "?mode=read_only&readOnly=false"} {
		projectRequest(t, h, "PUT", share+"modes-target/alpha"+query, "admin", "", 400)
		projectRequest(t, h, "PUT", share+"modes-all"+query, "admin", "", 400)
	}
	// The proxied modes share as the direct ones do (owner decision 2,
	// #487); readOnly is ignored beside them.
	for query, want := range map[string]string{
		"?mode=READ_ONLY_PROXIED": "READ_ONLY_PROXIED", "?mode=read_write_proxied&readOnly=true": "READ_WRITE_PROXIED",
	} {
		projectRequest(t, h, "PUT", share+"modes-target/alpha"+query, "admin", "", 204)
		mode("modes-target", want, false)
		projectRequest(t, h, "PUT", share+"modes-all"+query, "admin", "", 204)
		mode("modes-all", want, false)
		projectRequest(t, h, "DELETE", share+"modes-target/alpha", "admin", "", 204)
		projectRequest(t, h, "DELETE", share+"modes-all", "admin", "", 204)
	}
	// A missing repository is invalid input on both routes; a missing target
	// project stays 404.
	projectRequest(t, h, "PUT", share+"no-such-repo", "admin", "", 400)
	projectRequest(t, h, "PUT", share+"no-such-repo/alpha", "admin", "", 400)
	projectRequest(t, h, "PUT", share+"modes-target/no-such-project", "admin", "", 404)
	if a := status("modes-target"); len(a["shared_with_projects"].([]any)) != 0 || a["shared_with_all_projects"] != false {
		t.Fatalf("a refused share changed the stored shares: %+v", a)
	}

	projectRequest(t, h, "PUT", share+"modes-target/alpha?mode=Read_Only", "admin", "", 204)
	mode("modes-target", "READ_ONLY", true)
	for _, query := range []string{"", "?mode=READ_ONLY", "?readOnly=false"} {
		body := projectRequest(t, h, "PUT", share+"modes-target/alpha"+query, "admin", "", 409).Body.String()
		if !strings.Contains(body, "CONFLICT") || !strings.Contains(body, "already shared with project `alpha`") {
			t.Fatalf("repeated share body: %s", body)
		}
	}
	mode("modes-target", "READ_ONLY", true)
	// A share in another mode than the repository's shares is refused
	// rather than switching them (owner decision 6, #487) [I].
	for _, query := range []string{"", "?mode=READ_WRITE_PROXIED"} {
		body := projectRequest(t, h, "PUT", share+"modes-target/beta"+query, "admin", "", 400).Body.String()
		if !strings.Contains(body, "already shared with mode `READ_ONLY`") {
			t.Fatalf("mixed mode refusal body: %s", body)
		}
	}
	mode("modes-target", "READ_ONLY", true)

	// Shared with every project: no explicit target, and no switch to or
	// from READ_ONLY until an unshare.
	projectRequest(t, h, "PUT", share+"modes-all?readOnly=true", "admin", "", 204)
	projectRequest(t, h, "PUT", share+"modes-all?mode=READ_ONLY", "admin", "", 204)
	mode("modes-all", "READ_ONLY", true)
	projectRequest(t, h, "PUT", share+"modes-all/beta", "admin", "", 400)
	projectRequest(t, h, "PUT", share+"modes-all?mode=READ_WRITE", "admin", "", 400)
	projectRequest(t, h, "PUT", share+"modes-all", "admin", "", 400)
	mode("modes-all", "READ_ONLY", true)
	projectRequest(t, h, "DELETE", share+"modes-all", "admin", "", 204)
	projectRequest(t, h, "PUT", share+"modes-all?mode=READ_WRITE", "admin", "", 204)
	mode("modes-all", "READ_WRITE", false)
	if a := status("modes-all"); a["shared_with_all_projects"] != true || len(a["shared_with_projects"].([]any)) != 0 {
		t.Fatalf("re-share with all projects: %+v", a)
	}
}
