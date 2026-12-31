package artifacts_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/releasebundles"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// A new instance has the release-bundles repository, which every client
// write through the existing item operations is refused and every read
// serves, for a reader too; only bundle writes place content there. A
// deploy of any kind answers 7.x's 404, a copy or move from or to it 7.x's
// 400, and the other writes the format's 403.
func TestAccReleaseBundlesRepositoryRefusesClientWrites(t *testing.T) {
	w := newItemWorld(t, false)
	ctx := context.Background()
	var cfg struct {
		Key, Rclass, PackageType, Description, RepoLayoutRef string
	}
	rec := w.do(http.MethodGet, "/artifactory/api/repositories/"+accessapi.ReleaseBundlesRepository, "admin", "")
	wantStatus(t, rec, http.StatusOK)
	if err := json.Unmarshal(rec.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Key != "release-bundles" || cfg.Rclass != "local" || cfg.PackageType != "releasebundles" ||
		cfg.Description != "Release Bundles repository" || cfg.RepoLayoutRef != "simple-default" {
		t.Fatalf("the system repository is %s", rec.Body)
	}

	// Content a bundle write placed, from a blob a client deployed elsewhere.
	w.do(http.MethodPut, "/artifactory/libs-local/src/a.bin", "admin", "bundle content")
	held := w.item("libs-local", false, "src/a.bin")
	rb, err := w.db.Repos().Get(ctx, accessapi.ReleaseBundlesRepository)
	if err != nil {
		t.Fatal(err)
	}
	items := &item.Service{Store: w.db, Blobs: w.blobs, Formats: ecosystem.For}
	if _, err := items.PutBundle(ctx, item.BundlePut{
		Repo: rb, Path: "app/1.0/a.bin", SHA256: held.Actual.SHA256,
	}); err != nil {
		t.Fatal(err)
	}

	const file = "/artifactory/release-bundles/app/1.0/a.bin"
	for _, who := range []string{"admin", "reader"} {
		got := w.do(http.MethodGet, file, who, "")
		if got.Code != http.StatusOK || got.Body.String() != "bundle content" {
			t.Fatalf("%s downloads %d %q", who, got.Code, got.Body)
		}
		wantStatus(t, w.do(http.MethodGet, "/artifactory/api/storage/release-bundles/app/1.0/a.bin", who, ""),
			http.StatusOK)
		wantStatus(t, w.do(http.MethodGet, "/artifactory/api/storage/release-bundles/app", who, ""),
			http.StatusOK)
	}

	const notDeployed = "Could not find a local repository named release-bundles to deploy to."
	for name, req := range map[string]struct {
		method, path, body string
		headers            []string
	}{
		"a deploy":   {http.MethodPut, file, "replaced", nil},
		"a new file": {http.MethodPut, "/artifactory/release-bundles/app/2.0/b.bin", "new", nil},
		"a checksum deploy": {
			http.MethodPut, "/artifactory/release-bundles/app/2.0/c.bin", "",
			[]string{"X-Checksum-Deploy", "true", "X-Checksum-Sha256", held.Actual.SHA256},
		},
		"a checksum sidecar": {http.MethodPut, file + ".sha256", held.Actual.SHA256, nil},
		"a folder create":    {http.MethodPut, "/artifactory/release-bundles/app/3.0/", "", nil},
	} {
		rec := w.do(req.method, req.path, "admin", req.body, req.headers...)
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"message":"`+notDeployed+`"`) {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	refused := func(name string, code int, body string) {
		t.Helper()
		if code != http.StatusForbidden || !strings.Contains(body, releasebundles.Message) {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	for name, req := range map[string]struct {
		method, path, body string
		headers            []string
	}{
		"a property write": {
			http.MethodPut,
			"/artifactory/api/storage/release-bundles/app/1.0/a.bin?properties=k=v", "", nil,
		},
		"a property delete": {
			http.MethodDelete,
			"/artifactory/api/storage/release-bundles/app/1.0/a.bin?properties=k", "", nil,
		},
		"a file delete":   {http.MethodDelete, file, "", nil},
		"a folder delete": {http.MethodDelete, "/artifactory/release-bundles/app", "", nil},
	} {
		rec := w.do(req.method, req.path, "admin", req.body, req.headers...)
		refused(name, rec.Code, rec.Body.String())
	}
	transfer := `{"messages":[{"level":"ERROR","message":"` + item.ReleaseBundlesTransfer + `"}]}` + "\n"
	for _, op := range []string{"copy", "move"} {
		for _, path := range []string{
			"libs-local/src/a.bin?to=/release-bundles/app/4.0/a.bin",
			"release-bundles/app/1.0/a.bin?to=/libs-local/" + op + ".bin",
		} {
			rec := w.do(http.MethodPost, "/artifactory/api/"+op+"/"+path, "admin", "")
			if rec.Code != http.StatusBadRequest || rec.Body.String() != transfer {
				t.Errorf("a %s of %s: %d %s", op, path, rec.Code, rec.Body)
			}
		}
	}

	// Nothing a refused request asked for happened.
	if got := w.do(http.MethodGet, file, "admin", ""); got.Code != http.StatusOK || got.Body.String() != "bundle content" {
		t.Fatalf("after the refusals: %d %q", got.Code, got.Body)
	}
	for _, p := range []string{"app/2.0", "app/3.0", "app/4.0"} {
		wantStatus(t, w.do(http.MethodGet, "/artifactory/api/storage/release-bundles/"+p, "admin", ""),
			http.StatusNotFound)
	}
	for _, p := range []string{"copy.bin", "move.bin"} {
		wantStatus(t, w.do(http.MethodGet, "/artifactory/libs-local/"+p, "admin", ""), http.StatusNotFound)
	}

	// The repository cannot be deleted (400, as the trash can) and its key
	// cannot be created again.
	var failure struct{ StatusMsg string }
	del := w.do(http.MethodDelete, "/artifactory/api/repositories/release-bundles", "admin", "")
	if err := json.Unmarshal(del.Body.Bytes(), &failure); err != nil || del.Code != http.StatusBadRequest {
		t.Fatalf("delete of the repository: %d %s", del.Code, del.Body)
	}
	wantStatus(t, w.do(http.MethodGet, file, "admin", ""), http.StatusOK)
	create := w.do(http.MethodPut, "/artifactory/api/repositories/release-bundles", "admin",
		`{"key":"release-bundles","rclass":"local","packageType":"releasebundles"}`,
		"Content-Type", "application/json")
	if create.Code != http.StatusBadRequest || !strings.Contains(create.Body.String(), "reserved") {
		t.Fatalf("create of the reserved key: %d %s", create.Code, create.Body)
	}
}

// wantEnvelope fails unless rec is the Artifactory error envelope with one
// error of status and exactly message.
func wantEnvelope(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, message string) {
	t.Helper()
	var body struct {
		Errors []struct {
			Status  int    `json:"status"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != status ||
		len(body.Errors) != 1 || body.Errors[0].Status != status || body.Errors[0].Message != message {
		t.Errorf("%s: %d %s", what, rec.Code, rec.Body)
	}
}

// A release bundle v2 storing repository is a releasebundles repository
// whose key is release-bundles-v2 or ends in -release-bundles-v2. It
// serves every read, for a reader too, and refuses a client's writes with
// the 400s captured from 7.x against release-bundles-v2: a deploy of any
// kind and a folder create with the deploy's text, a property set, a
// property delete and an AQL property update with the property's, a delete
// with the text that names the repository and the path asked, and a copy
// or move from or to it with the transfer's report. Nothing a refused
// request asked for happens. A generic repository under such a key is an
// ordinary one, and an administrator may delete the storing repository
// with its content.
func TestAccReleaseBundlesV2RepositoryRefusesClientWrites(t *testing.T) {
	w := newItemWorld(t, false)
	ctx := context.Background()
	const key = "acc-release-bundles-v2"
	wantStatus(t, w.do(http.MethodPut, "/artifactory/api/repositories/"+key, "admin",
		`{"key":"`+key+`","rclass":"local","packageType":"releasebundles"}`,
		"Content-Type", "application/json"), http.StatusOK)

	// Content a bundle write placed, from a blob a client deployed elsewhere.
	w.do(http.MethodPut, "/artifactory/libs-local/src/a.bin", "admin", "bundle content")
	held := w.item("libs-local", false, "src/a.bin")
	rb, err := w.db.Repos().Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	items := &item.Service{Store: w.db, Blobs: w.blobs, Formats: ecosystem.For}
	if _, err := items.PutBundle(ctx, item.BundlePut{
		Repo: rb, Path: "app/1.0/a.bin", SHA256: held.Actual.SHA256,
		Properties: model.Properties{"k": {"v"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := items.MakeFolder(artifactevents.WithBundleWrite(ctx),
		item.Target{Repo: rb, Path: "empty"}, nil, ""); err != nil {
		t.Fatal(err)
	}

	const (
		base    = "/artifactory/" + key
		file    = base + "/app/1.0/a.bin"
		storage = "/artifactory/api/storage/" + key
	)
	for _, who := range []string{"admin", "reader"} {
		got := w.do(http.MethodGet, file, who, "")
		if got.Code != http.StatusOK || got.Body.String() != "bundle content" {
			t.Fatalf("%s downloads %d %q", who, got.Code, got.Body)
		}
		wantStatus(t, w.do(http.MethodGet, storage+"/app/1.0/a.bin", who, ""), http.StatusOK)
		wantStatus(t, w.do(http.MethodGet, storage+"/app", who, ""), http.StatusOK)
	}

	for name, req := range map[string]struct {
		method, path, body string
		headers            []string
	}{
		"a deploy":   {http.MethodPut, file, "replaced", nil},
		"a new file": {http.MethodPut, base + "/app/2.0/b.bin", "new", nil},
		"a checksum deploy": {
			http.MethodPut, base + "/app/2.0/c.bin", "",
			[]string{"X-Checksum-Deploy", "true", "X-Checksum-Sha256", held.Actual.SHA256},
		},
		"a checksum sidecar": {http.MethodPut, file + ".sha256", held.Actual.SHA256, nil},
		"a folder create":    {http.MethodPut, base + "/app/3.0/", "", nil},
	} {
		wantEnvelope(t, name, w.do(req.method, req.path, "admin", req.body, req.headers...),
			http.StatusBadRequest, item.StoringDeploy)
	}
	for name, req := range map[string]struct{ method, path, body string }{
		"a property set":    {http.MethodPut, storage + "/app/1.0/a.bin?properties=k=changed", ""},
		"a new property":    {http.MethodPut, storage + "/app/1.0/a.bin?properties=other=1", ""},
		"a property delete": {http.MethodDelete, storage + "/app/1.0/a.bin?properties=k", ""},
		"an AQL property update": {
			http.MethodPost, aqlURL,
			`properties.update({"item.repo":"` + key + `"}).keys("k").newValue("changed").dryRun("false")`,
		},
	} {
		wantEnvelope(t, name, w.do(req.method, req.path, "admin", req.body),
			http.StatusBadRequest, item.StoringProperty)
	}
	deleted := func(p string) string {
		return "Undeploy of path: '" + key + "/" + p + "' was canceled: " +
			"Forbidden to delete artifacts from Release Bundles repository " + key + "/" + p
	}
	wantEnvelope(t, "a file delete", w.do(http.MethodDelete, file, "admin", ""),
		http.StatusBadRequest, deleted("app/1.0/a.bin"))
	transfer := `{"messages":[{"level":"ERROR","message":"` + item.StoringTransfer + `"}]}` + "\n"
	for _, op := range []string{"copy", "move"} {
		for _, path := range []string{
			"libs-local/src/a.bin?to=/" + key + "/app/4.0/a.bin",
			key + "/app/1.0/a.bin?to=/libs-local/" + op + ".bin",
		} {
			rec := w.do(http.MethodPost, "/artifactory/api/"+op+"/"+path, "admin", "")
			if rec.Code != http.StatusBadRequest || rec.Body.String() != transfer {
				t.Errorf("a %s of %s: %d %s", op, path, rec.Code, rec.Body)
			}
		}
	}

	// A folder with content and an empty one are refused alike, each by
	// the path asked, and both stay.
	t.Run("FolderDelete", func(t *testing.T) {
		for _, folder := range []string{"app", "app/1.0", "empty"} {
			wantEnvelope(t, "a delete of the folder "+folder, w.do(http.MethodDelete, base+"/"+folder, "admin", ""),
				http.StatusBadRequest, deleted(folder))
			wantStatus(t, w.do(http.MethodGet, storage+"/"+folder, "admin", ""), http.StatusOK)
		}
	})

	// Nothing a refused request asked for happened.
	if got := w.do(http.MethodGet, file, "admin", ""); got.Code != http.StatusOK || got.Body.String() != "bundle content" {
		t.Fatalf("after the refusals: %d %q", got.Code, got.Body)
	}
	props := w.do(http.MethodGet, storage+"/app/1.0/a.bin?properties", "admin", "")
	var stored struct {
		Properties map[string][]string `json:"properties"`
	}
	if err := json.Unmarshal(props.Body.Bytes(), &stored); err != nil || props.Code != http.StatusOK ||
		len(stored.Properties) != 1 || len(stored.Properties["k"]) != 1 || stored.Properties["k"][0] != "v" {
		t.Fatalf("the properties after the refusals: %d %s", props.Code, props.Body)
	}
	for _, p := range []string{"app/2.0", "app/3.0", "app/4.0"} {
		wantStatus(t, w.do(http.MethodGet, storage+"/"+p, "admin", ""), http.StatusNotFound)
	}
	for _, p := range []string{"copy.bin", "move.bin"} {
		wantStatus(t, w.do(http.MethodGet, "/artifactory/libs-local/"+p, "admin", ""), http.StatusNotFound)
	}

	// The key alone makes no storing repository: the package type must be
	// releasebundles too.
	t.Run("GenericKeyIsOrdinary", func(t *testing.T) {
		const plain = "x-release-bundles-v2"
		wantStatus(t, w.do(http.MethodPut, "/artifactory/api/repositories/"+plain, "admin",
			`{"key":"`+plain+`","rclass":"local","packageType":"generic"}`,
			"Content-Type", "application/json"), http.StatusOK)
		wantStatus(t, w.do(http.MethodPut, "/artifactory/"+plain+"/a.bin", "admin", "a"), http.StatusCreated)
		wantStatus(t, w.do(http.MethodPut, "/artifactory/api/storage/"+plain+"/a.bin?properties=k=v", "admin", ""),
			http.StatusNoContent)
		wantStatus(t, w.do(http.MethodDelete, "/artifactory/"+plain+"/a.bin", "admin", ""), http.StatusNoContent)
		wantStatus(t, w.do(http.MethodGet, "/artifactory/"+plain+"/a.bin", "admin", ""), http.StatusNotFound)
	})

	// The repository is not a protected one: an administrator deletes it
	// with the file inside, as 7.x answers 200.
	wantStatus(t, w.do(http.MethodDelete, "/artifactory/api/repositories/"+key, "admin", ""), http.StatusOK)
	if _, err := w.db.Repos().Get(ctx, key); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("the deleted repository reads %v", err)
	}
	wantStatus(t, w.do(http.MethodGet, file, "admin", ""), http.StatusNotFound)
}
