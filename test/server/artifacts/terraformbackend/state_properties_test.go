package terraformbackend_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/terraformstate"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	tfbe "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraformbackend"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// tfbeWorld is an item world with the sealed Terraform backend repository
// tfbe-local holding workspace app's two states, and a work queue whose
// decryption runs only when a test asks.
func tfbeWorld(t *testing.T) (*itemWorld, *work.Queue) {
	t.Helper()
	k := tfbeKeys(t)
	var q *work.Queue
	w := newItemWorld(t, false, func(c *Config) {
		r := repo.Config{Key: "tfbe-local", Class: repo.Local, PackageType: repo.TerraformBackend}
		if err := c.Store.Repos().Create(context.Background(), *repo.Defaults(&r)); err != nil {
			t.Fatal(err)
		}
		c.FormatSettings = ecosystem.Settings{TerraformBackend: tfbe.Settings{Keys: k}}
		c.Keys = k
		var err error
		if q, err = work.New(c.Store, work.Options{}); err != nil {
			t.Fatal(err)
		}
		states := &terraformstate.Service{
			Items: &item.Service{Store: c.Store, Blobs: c.Blobs, Formats: c.FormatSettings.For},
			Keys:  k,
		}
		if err := states.RegisterWork(q); err != nil {
			t.Fatal(err)
		}
		c.Work = q
	})
	seedTfbe(t, w.db, w.blobs, k, "tfbe-local")
	return w, q
}

// Each state file carries terraform.creator and terraform.time.created
// (#2512), which the storage API lists and AQL and the property search find,
// as for any item property.
func TestAccStatePropertiesAreSearchable(t *testing.T) {
	w, _ := tfbeWorld(t)
	const ms = "1792576800001"
	props := w.do(http.MethodGet,
		"/artifactory/api/storage/tfbe-local/workspaces/app/state.latest.json?properties", "admin", "")
	wantStatus(t, props, http.StatusOK)
	if !strings.Contains(props.Body.String(), `"terraform.creator":["admin"]`) ||
		!strings.Contains(props.Body.String(), `"terraform.time.created":["`+ms+`"]`) {
		t.Fatalf("the state's properties: %s", props.Body)
	}

	aql := w.do(http.MethodPost, "/artifactory/api/search/aql", "admin",
		`items.find({"repo":"tfbe-local","@terraform.creator":"admin"}).include("name").sort({"$asc":["name"]})`)
	wantStatus(t, aql, http.StatusOK)
	var res struct {
		Results []map[string]any `json:"results"`
	}
	if err := json.Unmarshal(aql.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Results) != 2 || res.Results[0]["name"] != "state.1792576800000.json" ||
		res.Results[1]["name"] != "state.latest.json" {
		t.Fatalf("AQL on terraform.creator: %s", aql.Body)
	}

	search := w.do(http.MethodGet,
		"/artifactory/api/search/prop?terraform.time.created="+ms+"&repos=tfbe-local", "admin", "")
	wantStatus(t, search, http.StatusOK)
	if !strings.Contains(search.Body.String(), "/tfbe-local/workspaces/app/state.latest.json") ||
		strings.Count(search.Body.String(), `"uri"`) != 1 {
		t.Fatalf("the property search on terraform.time.created: %s", search.Body)
	}
}

// Turning encryptStates off through the repository API decrypts the states
// already stored, as JFrog's knowledge base says 7.x does (#2513): the
// update answers at once, and the queued work stores each state plain.
func TestAccEncryptStatesOffDecryptsStoredStates(t *testing.T) {
	w, q := tfbeWorld(t)
	const latest = "/artifactory/tfbe-local/workspaces/app/state.latest.json"
	if got := w.do(http.MethodGet, latest, "admin", ""); !crypt.IsSealed(got.Body.Bytes()) {
		t.Fatalf("before the update the state downloads as %q", got.Body)
	}
	update := w.do(http.MethodPost, "/artifactory/api/repositories/tfbe-local", "admin",
		`{"key":"tfbe-local","rclass":"local","packageType":"terraformbackend","encryptStates":false}`)
	wantStatus(t, update, http.StatusOK)
	if n, err := q.RunDue(context.Background(), tfbe.KindDecrypt); err != nil || n != 1 {
		t.Fatalf("the decryption ran %d times: %v", n, err)
	}
	for p, want := range map[string]string{
		latest: tfbeState(2),
		"/artifactory/tfbe-local/workspaces/app/state.1792576800000.json": tfbeState(1),
	} {
		got := w.do(http.MethodGet, p, "admin", "")
		wantStatus(t, got, http.StatusOK)
		if !bytes.Equal(got.Body.Bytes(), []byte(want)) {
			t.Errorf("%s downloads as %q after encryptStates was turned off", p, got.Body)
		}
	}
	info := w.do(http.MethodGet,
		"/artifactory/api/storage/tfbe-local/workspaces/app/state.latest.json", "admin", "")
	if !strings.Contains(info.Body.String(), sha256Hex(tfbeState(2))) {
		t.Fatalf("the storage API describes the decrypted state as %s", info.Body)
	}

	// Turned on again, the states already stored are sealed anew, as
	// captured on JFrog 7.184.0, and the backend API still reads them.
	update = w.do(http.MethodPost, "/artifactory/api/repositories/tfbe-local", "admin",
		`{"key":"tfbe-local","rclass":"local","packageType":"terraformbackend","encryptStates":true}`)
	wantStatus(t, update, http.StatusOK)
	if n, err := q.RunDue(context.Background(), tfbe.KindEncrypt); err != nil || n != 1 {
		t.Fatalf("the encryption ran %d times: %v", n, err)
	}
	for _, p := range []string{latest, "/artifactory/tfbe-local/workspaces/app/state.1792576800000.json"} {
		got := w.do(http.MethodGet, p, "admin", "")
		wantStatus(t, got, http.StatusOK)
		if !crypt.IsSealed(got.Body.Bytes()) {
			t.Errorf("%s downloads as %q after encryptStates was turned on", p, got.Body)
		}
	}
	current := w.do(http.MethodGet,
		"/artifactory/api/terraform/remote/v2/workspaces/tfbe-local__app/current-state-version", "admin", "")
	wantStatus(t, current, http.StatusOK)
	if !strings.Contains(current.Body.String(), `"serial":2`) {
		t.Fatalf("the current state after the encryption: %s", current.Body)
	}
}
