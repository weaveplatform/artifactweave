package api

import (
	"encoding/json"
	"testing"
)

// TestUnitDetailedBuildRun: a published document becomes JFrog's
// DetailedBuildRun, every member present: agents as name/version, an
// artifact's remotePath from its repository and path, structured members as
// text, the statuses as promotions with the last one's status released, and
// members of another JSON type read as their text. A document that is not
// JSON is an error.
func TestUnitDetailedBuildRun(t *testing.T) {
	doc := `{"name":"app","number":7,"started":"2026-12-01T09:30:00.000+0000",
		"buildAgent":{"name":"Gradle","version":"8.10"},"agent":{"name":"jfrog-cli-go"},
		"durationMillis":"1500","principal":"ci","artifactoryPrincipal":"deployer","url":"https://ci.example/7",
		"parentName":"up","parentNumber":"3","vcs":[{"revision":"abc"}],
		"modules":[{"id":"m","artifacts":[
			{"name":"a.jar","type":"jar","sha1":"s1","sha256":"s256","md5":"m5","path":"/org/a.jar","originalDeploymentRepo":"libs","properties":{"k":["v"]}},
			{"name":"b.jar","path":"org/b.jar"},
			{"name":"c.jar","remotePath":"libs/org/c.jar","path":"ignored","properties":{}}
		],"dependencies":[
			{"id":"lib","scopes":["compile","runtime"],"requestedBy":[["m"]]},
			{"id":"one","scopes":"test"}
		]}, "not a module"],
		"statuses":[{"status":"staged","repository":"stage","timestamp":"t1","user":"u"},{"status":"released","ciUser":"ci"}]}`
	r, err := NewDetailedBuildRun([]byte(doc), "artifactory-build-info")
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"name":"app","number":"7","started":"2026-12-01T09:30:00.000+0000","buildAgent":"Gradle/8.10",` +
		`"agent":"jfrog-cli-go","durationMillis":1500,"principal":"ci","artifactoryPrincipal":"deployer",` +
		`"url":"https://ci.example/7","parentName":"up","parentNumber":"3","buildRepo":"artifactory-build-info",` +
		`"modules":[{"id":"m","artifacts":[` +
		`{"name":"a.jar","type":"jar","sha1":"s1","sha256":"s256","md5":"m5","remotePath":"libs/org/a.jar","properties":"{\"k\":[\"v\"]}"},` +
		`{"name":"b.jar","type":"","sha1":"","sha256":"","md5":"","remotePath":"org/b.jar","properties":""},` +
		`{"name":"c.jar","type":"","sha1":"","sha256":"","md5":"","remotePath":"libs/org/c.jar","properties":""}],` +
		`"dependencies":[{"id":"lib","scopes":"compile,runtime","requestedBy":"[[\"m\"]]"},{"id":"one","scopes":"test","requestedBy":""}]}],` +
		`"releaseStatus":"released","promotionStatuses":[` +
		`{"status":"staged","comment":"","repository":"stage","timestamp":"t1","user":"u","ciUser":""},` +
		`{"status":"released","comment":"","repository":"","timestamp":"","user":"","ciUser":"ci"}]}`
	if string(got) != want {
		t.Fatalf("run\n got %s\nwant %s", got, want)
	}

	for _, tc := range []struct{ raw, want string }{
		{`{"durationMillis":12.7}`, `12`},
		{`{"durationMillis":"soon"}`, `0`},
		{`{"durationMillis":true}`, `0`},
	} {
		r, err := NewDetailedBuildRun([]byte(tc.raw), "")
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := json.Marshal(r.DurationMillis); string(got) != tc.want {
			t.Errorf("%s: durationMillis %s, want %s", tc.raw, got, tc.want)
		}
	}
	r, err = NewDetailedBuildRun([]byte(`{"agent":"plain","buildAgent":null,"modules":{}}`), "")
	if err != nil || r.Agent != "plain" || r.BuildAgent != "" || len(r.Modules) != 0 || r.Modules == nil {
		t.Fatalf("loose members: %+v %v", r, err)
	}
	if _, err := NewDetailedBuildRun([]byte(`[`), ""); err == nil {
		t.Fatal("a document that is not JSON was read")
	}
}

// TestUnitBuildTextHelpers: a member of another type reads as its text.
func TestUnitBuildTextHelpers(t *testing.T) {
	if got := jsonText(json.RawMessage(`{bad`)); got != "{bad" {
		t.Fatalf("an invalid value's text %q", got)
	}
	if got := texts(json.RawMessage(`null`)); got != nil {
		t.Fatalf("null as a list %v", got)
	}
}
