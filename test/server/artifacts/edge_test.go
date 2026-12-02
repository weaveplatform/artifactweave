package artifacts_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// edgeWorld is the item world with the edge role on or off and
// artifactory-edge-uploads seeded, as an edge's start creates it.
func edgeWorld(t *testing.T, edge bool) *itemWorld {
	t.Helper()
	w := newItemWorld(t, false, func(c *Config) { c.EdgeRole = edge })
	for _, c := range []repo.Config{
		artifactsapi.EdgeUploads(),
		{Key: "fed-local", Class: repo.Federated},
		{Key: "docker-local", Class: repo.Local, PackageType: repo.Docker},
	} {
		if err := w.db.Repos().Create(t.Context(), *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

// wantMessage fails t unless body is the Artifactory error envelope
// with status and a message containing msg.
func wantMessage(t *testing.T, body string, status int, msg string) {
	t.Helper()
	var env struct {
		Errors []struct {
			Status  int    `json:"status"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal([]byte(body), &env); err != nil || len(env.Errors) != 1 ||
		env.Errors[0].Status != status || !strings.Contains(env.Errors[0].Message, msg) {
		t.Fatalf("body %s, want %d %q", body, status, msg)
	}
}

// On an edge a client's direct write into any local or federated
// repository but artifactory-edge-uploads is a 403 in the Artifactory
// envelope; the uploads repository takes the write, and reads are
// untouched. Without the role every write lands.
func TestAccEdgeRefusesDirectUploads(t *testing.T) {
	writes := []struct{ method, path, body string }{
		{http.MethodPut, "/artifactory/libs-local/a.txt", "abc"},
		{http.MethodPut, "/artifactory/fed-local/a.txt", "abc"},
		{http.MethodPut, "/artifactory/libs-local/folder/", ""},
		{http.MethodPut, "/artifactory/virt/v.txt", "abc"},
	}
	t.Run("edge", func(t *testing.T) {
		w := edgeWorld(t, true)
		for _, c := range writes {
			rec := w.do(c.method, c.path, "admin", c.body)
			wantStatus(t, rec, http.StatusForbidden)
			wantMessage(t, rec.Body.String(), http.StatusForbidden, "is read-only on an edge")
		}
		wantStatus(t, w.do(http.MethodPut, "/artifactory/"+artifactsapi.EdgeUploadsRepository+"/a.txt", "admin", "abc"),
			http.StatusCreated)
		wantStatus(t, w.do(http.MethodGet, "/artifactory/"+artifactsapi.EdgeUploadsRepository+"/a.txt", "admin", ""),
			http.StatusOK)
		wantStatus(t, w.do(http.MethodPost, "/v2/docker-local/app/blobs/uploads/?digest="+
			"sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad", "admin", "abc"),
			http.StatusForbidden)
	})
	t.Run("off", func(t *testing.T) {
		w := edgeWorld(t, false)
		for _, c := range writes {
			if rec := w.do(c.method, c.path, "admin", c.body); rec.Code != http.StatusCreated {
				t.Fatalf("%s %s: %d %s", c.method, c.path, rec.Code, rec.Body)
			}
		}
	})
}

// On an edge the repositories API refuses a remote that is not smart and a
// federated repository with 400, and deleting artifactory-edge-uploads
// with 403; a Smart Remote saves. Without the role each is ordinary.
func TestAccEdgeRepositoryRefusals(t *testing.T) {
	plain := `{"rclass":"remote","packageType":"generic","url":"https://up.example"}`
	smart := `{"rclass":"remote","packageType":"generic","url":"https://up.example","contentSynchronisation":{"enabled":true}}`
	fed := `{"rclass":"federated","packageType":"generic"}`
	t.Run("edge", func(t *testing.T) {
		w := edgeWorld(t, true)
		for _, c := range []struct{ method, key, body, msg string }{
			{http.MethodPut, "plain", plain, artifactsapi.MsgEdgeRemote},
			{http.MethodPut, "fed", fed, artifactsapi.MsgEdgeFederation},
			{http.MethodPost, "up", `{"description":"d"}`, artifactsapi.MsgEdgeRemote},
		} {
			rec := w.do(c.method, "/artifactory/api/repositories/"+c.key, "admin", c.body,
				"Content-Type", "application/json")
			wantStatus(t, rec, http.StatusBadRequest)
			wantMessage(t, rec.Body.String(), http.StatusBadRequest, c.msg)
		}
		wantStatus(t, w.do(http.MethodPut, "/artifactory/api/repositories/smart", "admin", smart,
			"Content-Type", "application/json"), http.StatusOK)
		wantStatus(t, w.do(http.MethodPost, "/artifactory/api/repositories/fed-local", "admin", `{"description":"d"}`,
			"Content-Type", "application/json"), http.StatusOK)
		rec := w.do(http.MethodDelete, "/artifactory/api/repositories/"+artifactsapi.EdgeUploadsRepository, "admin", "")
		wantStatus(t, rec, http.StatusForbidden)
		if !strings.Contains(rec.Body.String(), artifactsapi.MsgEdgeUploadsDelete) {
			t.Fatalf("body %s", rec.Body)
		}
	})
	t.Run("off", func(t *testing.T) {
		w := edgeWorld(t, false)
		for key, body := range map[string]string{"plain": plain, "fed": fed} {
			wantStatus(t, w.do(http.MethodPut, "/artifactory/api/repositories/"+key, "admin", body,
				"Content-Type", "application/json"), http.StatusOK)
		}
		wantStatus(t, w.do(http.MethodDelete, "/artifactory/api/repositories/"+artifactsapi.EdgeUploadsRepository,
			"admin", ""), http.StatusOK)
	})
}
