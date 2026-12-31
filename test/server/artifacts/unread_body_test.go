package artifacts_test

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

func TestAccItemMutationsIgnoreRequestBody(t *testing.T) {
	w := newItemWorld(t, false)
	w.put("/artifactory/libs-local/original", "payload")
	w.put("/artifactory/libs-local/team/original", "payload")
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{http.MethodPost, "/artifactory/api/copy/libs-local/original?to=/other-local/copied", http.StatusOK},
		{http.MethodPost, "/artifactory/api/move/other-local/copied?to=/other-local/moved", http.StatusOK},
		{http.MethodDelete, "/artifactory/other-local/moved", http.StatusNoContent},
		{http.MethodPost, "/artifactory/api/zap/up-cache", http.StatusOK},
		{http.MethodPost, "/artifactory/api/copy/libs-local/team/original?to=/other-local/team/copied", http.StatusOK},
		{http.MethodPost, "/artifactory/api/move/other-local/team/copied?to=/other-local/team/moved", http.StatusOK},
		{http.MethodDelete, "/artifactory/other-local/team/moved", http.StatusNoContent},
		{http.MethodPost, "/artifactory/api/trash/restore/other-local/team/moved?to=other-local", http.StatusAccepted},
		{http.MethodDelete, "/artifactory/api/trash/clean/other-local/moved", http.StatusNoContent},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			rec := support.DoWithBody(t, w.h, tc.method, tc.path, support.Basic("admin", "pw"), support.UnreadBody(t))
			wantStatus(t, rec, tc.status)
		})
	}
}

// These mounts accept all verbs in chi but have no successful operation
// for the listed methods. Confirm the actual handler's refusal with a store,
// a caller and, where applicable, a repository of the right type.
func TestAccRefusedMutationsIgnoreRequestBody(t *testing.T) {
	w := newItemWorld(t, false)
	for _, kind := range []repo.PackageType{repo.Composer, repo.Conan, repo.Docker, repo.Terraform} {
		c := repo.Config{Key: string(kind) + "-body", Class: repo.Local, PackageType: kind}
		if err := w.db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	const mutations = "POST PUT PATCH DELETE"
	for _, tc := range []struct {
		methods, path, pattern string
		status                 int
	}{
		{mutations, "/.well-known/terraform.json", "/.well-known/terraform.json", 405},
		{mutations, "/apptrust/example", "/apptrust/*", 501},
		{mutations, "/lifecycle/example", "/lifecycle/*", 404},
		{mutations, "/mc/example", "/mc/*", 404},
		{mutations, "/xray/example", "/xray/*", 501},
		{mutations, "/v2", "/v2", 405},
		{mutations, "/artifactory/api/conan/conan-body/", "/artifactory/api/conan/{repoKey}/", 404},
		{mutations, "/artifactory/api/docker/docker-body/v2", "/artifactory/api/docker/{repoKey}/v2", 405},
		{mutations, "/artifactory/api/docker/docker-body/v2/_catalog", "/artifactory/api/docker/{repo-key}/v2/_catalog", 405},
		{mutations, "/artifactory/api/docker/docker-body/v2/app/tags/list", "/artifactory/api/docker/{repo-key}/v2/{imageName}/tags/list", 405},
		{mutations, "/artifactory/api/terraform/terraform-body/example", "/artifactory/api/terraform/*", 404},
		{"POST", "/artifactory/api/system/configuration", "/artifactory/api/system/configuration", 501},
		{"POST", "/lifecycle/api/v2/release_bundle/import", "/lifecycle/api/v2/release_bundle/import", 501},
		{"POST PATCH", "/artifactory/api/conan/conan-body/v2/ping", "/artifactory/api/conan/{repoKey}/*", 405},
		{"DELETE PUT PATCH", "/artifactory/api/composer/composer-body/reindex", "/artifactory/api/composer/*", 405},
	} {
		for _, method := range strings.Fields(tc.methods) {
			t.Run(method+" "+tc.path, func(t *testing.T) {
				if got := w.h.(chi.Router).Find(chi.NewRouteContext(), method, tc.path); got != tc.pattern {
					t.Fatalf("matched %q, want %q", got, tc.pattern)
				}
				rec := support.DoWithBody(t, w.h, method, tc.path, support.Basic("admin", "pw"), support.UnreadBody(t))
				wantStatus(t, rec, tc.status)
			})
		}
	}
}

func TestAccDockerCancellationIgnoresRequestBody(t *testing.T) {
	w := newItemWorld(t, false)
	c := repo.Config{Key: "docker-body", Class: repo.Local, PackageType: repo.Docker}
	if err := w.db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{"/v2/docker-body/", "/artifactory/api/docker/docker-body/v2/"} {
		t.Run(prefix, func(t *testing.T) {
			path := prefix + "app/blobs/uploads/"
			started := w.do(http.MethodPost, path, "admin", "")
			wantStatus(t, started, http.StatusAccepted)
			location, err := url.Parse(started.Header().Get("Location"))
			if err != nil {
				t.Fatal(err)
			}
			id := started.Header().Get("Docker-Upload-UUID")
			if id == "" || !strings.HasSuffix(location.Path, "/"+id) {
				t.Fatalf("unexpected upload location %q", location.Path)
			}
			rec := support.DoWithBody(t, w.h, http.MethodDelete, path+id, support.Basic("admin", "pw"), support.UnreadBody(t))
			wantStatus(t, rec, http.StatusNoContent)
		})
	}
}

func TestAccDeploymentBodyBranches(t *testing.T) {
	w := newItemWorld(t, false)
	c := repo.Config{Key: "pypi-body", Class: repo.Local, PackageType: repo.PyPI}
	if err := w.db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/artifactory/libs-local/simple", "/artifactory/libs-local/group/file", "/artifactory/api/pypi/pypi-body/group/file"} {
		t.Run(path, func(t *testing.T) {
			w.put(path, "payload")
			headers := support.Basic("admin", "pw")
			sum := sha1Hex("payload")
			body := strings.NewReader(sum + "  " + strings.Repeat("x", 257-len(sum)-2))
			rec := support.DoWithBody(t, w.h, http.MethodPut, path+".sha1", headers, body)
			wantStatus(t, rec, http.StatusCreated)
			if left := body.Len(); left != 1 {
				t.Fatalf("sidecar left %d bytes unread, want 1", left)
			}
			rec = support.DoWithBody(t, w.h, http.MethodPut, path+"-folder/", headers, support.UnreadBody(t))
			wantStatus(t, rec, http.StatusCreated)
			headers["X-Checksum-Deploy"] = "true"
			headers["X-Checksum-Sha1"] = sum
			rec = support.DoWithBody(t, w.h, http.MethodPut, path+"-copy", headers, support.UnreadBody(t))
			wantStatus(t, rec, http.StatusCreated)
		})
	}
}

func TestAccPackageOperationsIgnoreRequestBody(t *testing.T) {
	w := newItemWorld(t, false)
	for _, kind := range []repo.PackageType{repo.MachineLearning, repo.Chef, repo.Nix, repo.Puppet, repo.Helm} {
		c := repo.Config{Key: string(kind) + "-body", Class: repo.Local, PackageType: kind}
		if err := w.db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	w.put("/artifactory/helm-body/charts/readme.txt", "chart folder")
	for _, path := range []string{
		"machinelearning/machinelearning-body/model/classifier/start-transaction",
		"machinelearning/machinelearning-body/model/tagger/start-transaction/1",
		"machinelearning/machinelearning-body/model/team/classifier/start-transaction",
		"machinelearning/machinelearning-body/model/team/tagger/start-transaction/1",
		"chef/chef-body/reindex", "nix/nix-body/reindex", "puppet/puppet-body/reindex", "helm/helm-body/charts/reindex",
	} {
		t.Run(path, func(t *testing.T) {
			rec := support.DoWithBody(t, w.h, http.MethodPost, "/artifactory/api/"+path, support.Basic("admin", "pw"), support.UnreadBody(t))
			wantStatus(t, rec, http.StatusOK)
		})
	}
}

// The two AQL endpoints use the same byte budget before parsing a query.
// Read one additional byte in the fixture to distinguish a capped read from
// simply consuming the whole invalid request and rejecting it afterward.
func TestAccAQLRequestReadBound(t *testing.T) {
	w := newItemWorld(t, false)
	const limit = 4*aql.MaxLength + 1
	for _, path := range []string{"/artifactory/api/search/aql", "/artifactory/api/retention/search"} {
		t.Run(path, func(t *testing.T) {
			body := strings.NewReader(strings.Repeat("x", limit+1))
			rec := support.DoWithBody(t, w.h, http.MethodPost, path, support.Basic("admin", "pw"), body)
			wantStatus(t, rec, http.StatusBadRequest)
			if n := body.Len(); n != 1 {
				t.Fatalf("handler left %d bytes unread, want 1", n)
			}
		})
	}
}

func TestAccCargoYankIgnoresRequestBody(t *testing.T) {
	w := newItemWorld(t, false)
	c := repo.Config{Key: "cargo-body", Class: repo.Local, PackageType: repo.Cargo}
	if err := w.db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
		t.Fatal(err)
	}
	crate := support.TarGz(t, map[string]string{"widget-1.0.0/Cargo.toml": "[package]\nname = \"widget\"\nversion = \"1.0.0\"\n"})
	w.put("/artifactory/cargo-body/crates/widget/widget-1.0.0.crate", crate)
	for _, tc := range []struct{ method, action string }{{http.MethodDelete, "yank"}, {http.MethodPut, "unyank"}} {
		t.Run(tc.action, func(t *testing.T) {
			path := "/artifactory/api/cargo/cargo-body/api/v1/crates/widget/1.0.0/" + tc.action
			rec := support.DoWithBody(t, w.h, tc.method, path, support.Basic("admin", "pw"), support.UnreadBody(t))
			wantStatus(t, rec, http.StatusOK)
		})
	}
}

// Each request has an unknown wire length. A reader with limit+2 bytes
// distinguishes the one excess byte read for validation from an unrestricted read.
func TestAccPackageMetadataRequestReadBounds(t *testing.T) {
	w := newItemWorld(t, false)
	for _, c := range []repo.Config{
		{Key: "bower-body", Class: repo.Virtual, PackageType: repo.Bower},
		{Key: "gems-body", Class: repo.Local, PackageType: repo.Gems},
		{Key: "hf-body", Class: repo.Local, PackageType: repo.HuggingFaceML},
		{Key: "go-body", Class: repo.Local, PackageType: repo.Go},
	} {
		if err := w.db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	const hf = "huggingfaceml/hf-body/"
	const form = "application/x-www-form-urlencoded"
	for _, tc := range []struct {
		method, path, media string
		limit               int
	}{
		{"POST", "bower/bower-body/packages", form, 8192},
		{"PUT", "go/go-body/example.org/demo/@v/v1.0.0.info", "application/json", 64 << 10},
		{"DELETE", "gems/gems-body/api/v1/gems/yank", form, 4096},
		{"DELETE", "gems/gems-body/api/v1/yank", form, 4096},
		{"POST", hf + "api/artifactweave/migrations/legacy-layout", "application/json", 8192},
		{"POST", hf + "api/repos/create", "application/json", 1 << 20},
		{"POST", hf + "api/models/acme/demo/branch/new", "application/json", 1 << 20},
		{"POST", hf + "api/datasets/acme/demo/branch/new", "application/json", 1 << 20},
		{"POST", hf + "api/models/acme/demo/preupload/main", "application/json", 1 << 20},
		{"POST", hf + "api/datasets/acme/demo/preupload/main", "application/json", 1 << 20},
		{"POST", hf + "acme/demo.git/info/lfs/objects/batch", "application/vnd.git-lfs+json", 1 << 20},
		{"POST", hf + "datasets/acme/demo.git/info/lfs/objects/batch", "application/vnd.git-lfs+json", 1 << 20},
	} {
		t.Run(tc.path, func(t *testing.T) {
			body := strings.NewReader(strings.Repeat(" ", tc.limit+2))
			headers := support.Basic("admin", "pw")
			headers["Content-Type"] = tc.media
			rec := support.DoWithBody(t, w.h, tc.method, "/artifactory/api/"+tc.path, headers, io.LimitReader(body, int64(body.Len())))
			wantStatus(t, rec, http.StatusBadRequest)
			if left := body.Len(); left != 1 {
				t.Fatalf("handler left %d bytes unread, want 1", left)
			}
		})
	}
}

func TestAccComposerReindexIgnoresRequestBody(t *testing.T) {
	w := newItemWorld(t, false)
	c := repo.Config{Key: "composer-body", Class: repo.Local, PackageType: repo.Composer}
	if err := w.db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
		t.Fatal(err)
	}
	const path = "/artifactory/api/composer/composer-body/reindex"
	router := w.h.(chi.Router)
	if got := router.Find(chi.NewRouteContext(), http.MethodPost, path); got != "/artifactory/api/composer/*" {
		t.Fatalf("reindex matched %s", got)
	}
	rec := support.DoWithBody(t, w.h, http.MethodPost, path, support.Basic("admin", "pw"), support.UnreadBody(t))
	wantStatus(t, rec, http.StatusOK)
	if got := rec.Body.String(); got != "Composer repository metadata verified.\n" {
		t.Fatalf("reindex response %q", got)
	}
}
