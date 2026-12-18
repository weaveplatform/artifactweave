package delivery_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/delivery"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/delivery/deliverytest"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	relapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

var (
	at     = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	origin = delivery.Origin{JPDOrigin: "https://aw.example", InstanceID: "jfrt@0001"}
	user   = outbox.Actor{Name: "alice", Realm: "internal"}
	local  = artapi.EventRepository{Key: "libs-local", ProjectKey: "proj"}
)

func raw(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func file(path string) artapi.EventArtifact {
	return artapi.EventArtifact{Repository: local, ID: 1, Path: path}
}

func image(repo, tag string) artapi.EventImage {
	return artapi.EventImage{
		Repository: artapi.EventRepository{Key: repo}, Name: "app", Tag: tag, Digest: "sha256:abc",
		Manifest: "app/" + tag + "/manifest.json", Size: 528, ImageType: "docker",
		Platforms: []artapi.EventPlatform{{Architecture: "amd64", OS: "linux"}},
	}
}

func bundle() relapi.EventBundle { return relapi.EventBundle{Name: "b", Version: "1.0"} }

// producerEvents are one committed event per fixture, as the producers
// write them.
func producerEvents(t *testing.T) map[string]struct {
	topic   string
	payload []byte
} {
	meta := artapi.EventMetadata{Version: 1, Outcome: "success", Actor: user}
	src := file("org/app.jar")
	return map[string]struct {
		topic   string
		payload []byte
	}{
		"artifact": {artapi.ArtifactDeployed, raw(t, artapi.ArtifactEvent{
			EventMetadata: meta, Item: file("org/app.jar"), Size: 3, SHA256: "e3b0",
		})},
		"artifact-transfer": {artapi.ArtifactMoved, raw(t, artapi.ArtifactEvent{
			EventMetadata: meta, Item: artapi.EventArtifact{Repository: artapi.EventRepository{Key: "libs-release"}, Path: "org/app.jar"},
			Source: &src, Size: 3, SHA256: "e3b0",
		})},
		"artifact-property": {artapi.PropertyAdded, raw(t, artapi.PropertyEvent{
			EventMetadata: meta, Item: file("org/app.jar"), Property: "qa", Values: []string{"passed"}, Size: 3, SHA256: "e3b0",
		})},
		"docker": {artapi.DockerPushed, raw(t, artapi.DockerEvent{EventMetadata: meta, Image: image("docker-local", "1.0")})},
		"docker-promoted": {artapi.DockerPromoted, raw(t, func() artapi.DockerEvent {
			source := image("docker-local", "1.0")
			return artapi.DockerEvent{EventMetadata: meta, Image: image("docker-prod", "2.0"), Source: &source}
		}())},
		"build": {artapi.BuildUploaded, raw(t, artapi.BuildEvent{
			EventMetadata: meta, Build: artapi.EventBuild{ID: 1, Name: "app", Number: "42", Started: at},
		})},
		"release-bundle": {relapi.ReleaseBundleCreated, raw(t, relapi.BundleEvent{Bundle: bundle()})},
		"distribution": {relapi.DistributionDistributeStarted, raw(t, relapi.DistributionEvent{
			Bundle: bundle(), TrackerID: 7, Kind: relapi.TrackerDistribute, Status: "In progress",
			Sites: []relapi.EventSite{{ServiceID: "jfrt@edge", Name: "edge-eu"}},
		})},
		"destination": {relapi.DestinationReceived, raw(t, relapi.DestinationEvent{Bundle: bundle(), TrackerID: 7})},
		"artifactory-release-bundle": {relapi.ArtifactoryBundleReceived, raw(t, relapi.ArtifactoryBundleEvent{
			Bundle: bundle(), TrackerID: 7, Source: "jfrt@src",
		})},
		"user": {accessapi.UserLocked, raw(t, accessapi.UserLockedEvent{
			User: "bob", Account: &accessapi.EventUser{
				Email: "bob@example.com", Groups: []string{"readers"}, Realm: "internal", Status: "locked",
				LastLoggedIn: at, ProfileUpdatable: true,
			},
		})},
	}
}

func TestUnitDeliveryPayloadsMatchTheDocumentedFixtures(t *testing.T) {
	fixtures, err := deliverytest.Fixtures()
	if err != nil {
		t.Fatal(err)
	}
	events := producerEvents(t)
	if len(fixtures) != len(events) {
		t.Fatalf("%d fixtures, %d producer events", len(fixtures), len(events))
	}
	for _, fx := range fixtures {
		t.Run(fx.Name, func(t *testing.T) {
			if fx.Source == "" || fx.UpdatedAt == "" || len(fx.EventTypes) == 0 || len(fx.Inferred) == 0 {
				t.Fatalf("fixture lacks its source, date, event types or [I] list: %+v", fx)
			}
			e, ok := events[fx.Name]
			if !ok {
				t.Fatalf("no producer event for fixture %s", fx.Name)
			}
			f, ok, err := delivery.FactsOf(e.topic, e.payload, at)
			if err != nil || !ok {
				t.Fatalf("FactsOf = %v, %v", ok, err)
			}
			if string(f.Domain) != fx.Domain {
				t.Fatalf("domain %s, fixture %s", f.Domain, fx.Domain)
			}
			body := origin.Body("sub", f)
			if err := deliverytest.Shape(fx.Payload, body); err != nil {
				t.Fatalf("%v\n%s", err, body)
			}
		})
	}
}

func TestUnitDeliveryFactsValues(t *testing.T) {
	events := producerEvents(t)
	body := func(name string) string {
		e := events[name]
		f, _, err := delivery.FactsOf(e.topic, e.payload, at)
		if err != nil {
			t.Fatal(err)
		}
		return string(f.Data)
	}
	for name, want := range map[string]string{
		"artifact":          `{"repo_key":"libs-local","path":"org/app.jar","name":"app.jar","sha256":"e3b0","size":3}`,
		"artifact-transfer": `{"repo_key":"libs-local","path":"org/app.jar","name":"app.jar","sha256":"e3b0","size":3,"source_repo_path":"libs-local","target_repo_path":"libs-release"}`,
		"artifact-property": `{"repo_key":"libs-local","path":"org/app.jar","name":"app.jar","sha256":"e3b0","size":3,"property_key":"qa","property_values":["passed"]}`,
		"docker-promoted": `{"repo_key":"docker-local","path":"app/1.0/manifest.json","name":"manifest.json","sha256":"abc","size":528,` +
			`"image_name":"app","tag":"1.0","platforms":[{"architecture":"amd64","os":"linux"}],"image_type":"docker","target_repo":"docker-prod","target_tag":"2.0"}`,
		"build": `{"build_name":"app","build_number":"42","build_started":"2026-12-17T10:00:00.000+0000","build_repo":"artifactory-build-info"}`,
		"distribution": `{"release_bundle_name":"b","release_bundle_version":"1.0","release_bundle_size":0,` +
			`"edge_node_info_list":[{"edge_node_name":"edge-eu","edge_node_address":"jfrt@edge"}],"status_message":"In progress","transaction_id":7}`,
		"destination": `{"release_bundle_name":"b","release_bundle_version":"1.0","status_message":"Release bundle received!"}`,
		"user": `{"admin":false,"disable_ui_access":false,"email":"bob@example.com","groups":["readers"],"internal_password_disabled":false,` +
			`"last_logged_in":"2026-12-17T10:00:00Z","profile_updatable":true,"realm":"internal","status":"locked","username":"bob"}`,
	} {
		if got := body(name); got != want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, want)
		}
	}
}

func TestUnitDeliveryFactsSkipsWhatNoWebhookSends(t *testing.T) {
	folder := file("org")
	folder.Folder = true
	cacheVariant := file("org/app.jar")
	cacheVariant.Variant = "raw"
	for name, e := range map[string]struct {
		topic   string
		payload []byte
	}{
		"folder":         {artapi.ArtifactDeployed, raw(t, artapi.ArtifactEvent{Item: folder})},
		"cache variant":  {artapi.ArtifactCached, raw(t, artapi.ArtifactEvent{Item: cacheVariant})},
		"no repository":  {artapi.PropertyAdded, raw(t, artapi.PropertyEvent{})},
		"docker no repo": {artapi.DockerDeleted, raw(t, artapi.DockerEvent{})},
		"unknown topic":  {"repository.created", []byte(`{}`)},
	} {
		if _, ok, err := delivery.FactsOf(e.topic, e.payload, at); ok || err != nil {
			t.Errorf("%s: ok %v, err %v", name, ok, err)
		}
	}
	if _, _, err := delivery.FactsOf(artapi.ArtifactDeployed, []byte(`{`), at); err == nil {
		t.Error("an unreadable payload decoded")
	}
	if len(delivery.Topics()) < 30 {
		t.Errorf("only %d topics", len(delivery.Topics()))
	}
}

func TestUnitDeliveryPropertyOfARepositoryRoot(t *testing.T) {
	root := file(".")
	f, ok, err := delivery.FactsOf(artapi.PropertyDeleted, raw(t, artapi.PropertyEvent{Item: root, Property: "k"}), at)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if !strings.Contains(string(f.Data), `"path":"","name":""`) || !strings.Contains(string(f.Data), `"property_values":[]`) {
		t.Errorf("root property data %s", f.Data)
	}
}

func TestUnitDeliveryDestinationStatusMessages(t *testing.T) {
	for topic, want := range map[string]string{
		relapi.DestinationDeleteStarted:         "Release bundle deletion started",
		relapi.DestinationDeleteCompleted:       "Release bundle deleted",
		relapi.DestinationDeleteFailed:          "Release bundle deletion failed",
		relapi.ArtifactoryBundleDeleteCompleted: "Release bundle deleted",
	} {
		var payload []byte
		if strings.HasPrefix(topic, "destination") {
			payload = raw(t, relapi.DestinationEvent{Bundle: bundle()})
		} else {
			payload = raw(t, relapi.ArtifactoryBundleEvent{Bundle: bundle()})
		}
		f, _, err := delivery.FactsOf(topic, payload, at)
		if err != nil || !strings.Contains(string(f.Data), want) {
			t.Errorf("%s: %s, %v", topic, f.Data, err)
		}
	}
	f, _, _ := delivery.FactsOf(relapi.DestinationDeleteFailed, raw(t, relapi.DestinationEvent{Bundle: bundle(), Error: "edge refused"}), at)
	if !strings.Contains(string(f.Data), "edge refused") {
		t.Errorf("failure message %s", f.Data)
	}
}
