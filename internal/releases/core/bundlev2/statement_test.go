package bundlev2

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

const (
	// fixtureFile is the 14-byte file of the example on research 47.
	fixtureFile = "hello, world!\n"
	// fixtureDocument stands for a build-info document; only its digest is
	// in a statement.
	fixtureDocument = `{"version":"1.0.1","name":"example","number":"1","started":"2026-12-30T19:20:00.000+0000"}`
	fixtureInstance = "jfrt@01234567-89ab-4cde-8f01-23456789abcd"
)

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func fixtureVersion() model.Version {
	return model.Version{
		Key:    model.VersionKey{Repository: model.DefaultRepository, Name: "example", Version: "1.0.0"},
		Status: model.VersionCompleted, ServiceID: fixtureInstance, CreatedBy: "admin",
		Created: time.Date(2026, 12, 30, 19, 24, 33, 91_000_000, time.UTC),
	}
}

func fixtureFiles() []model.VersionFile {
	return []model.VersionFile{{
		PackageType: "generic", Path: "app/a.txt", SourceRepository: "src-local",
		SHA256: sha256Hex(fixtureFile), Size: int64(len(fixtureFile)), Role: RoleStandalone,
		Properties: []model.Property{{Key: "build.name", Values: []string{"example"}}},
	}}
}

func artifactsSource() Source {
	return Source{ID: 1, Type: SourceArtifacts, Artifacts: []string{"src-local/app/a.txt"}}
}

func buildsSource() Source {
	return Source{ID: 2, Type: SourceBuilds, Builds: []SourceBuild{{
		Name: "example", Number: "1", Repository: "artifactory-build-info", SHA256: sha256Hex(fixtureDocument),
		Started: time.Date(2026, 12, 30, 19, 20, 0, 0, time.UTC),
	}}}
}

func golden(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func encoded(t *testing.T, st Statement) string {
	t.Helper()
	b, err := st.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// researchExample returns the statement printed on research 47, "What a
// version is", on one line without spaces and with the three values the
// capture left out filled in.
func researchExample(t *testing.T) string {
	t.Helper()
	page, err := os.ReadFile(filepath.Join(repopath.Root(t), "docs", "research", "47-release-lifecycle.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(page), "\r\n", "\n")
	_, after, found := strings.Cut(text, "The payload is an in-toto Statement v1:\n\n```json\n")
	if !found {
		t.Fatal("research 47 no longer introduces the statement example")
	}
	example, _, found := strings.Cut(after, "\n```")
	if !found {
		t.Fatal("research 47's statement example is not closed")
	}
	for from, to := range map[string]string{
		"7372b75d…":    sha256Hex(fixtureFile),
		"<user>":       "admin",
		"<service id>": fixtureInstance,
	} {
		if !strings.Contains(example, from) {
			t.Fatalf("research 47's statement example no longer holds %q", from)
		}
		example = strings.Replace(example, from, to, 1)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(example)); err != nil {
		t.Fatal(err)
	}
	return compact.String()
}

// TestUnitBundleV2StatementMatchesCapture: a statement built from a version
// with an ARTIFACTS source equals, byte for byte, the captured example of
// research 47 written compactly, and one with an added BUILDS source the
// second golden file, which fixes this server's own choices for a build.
func TestUnitBundleV2StatementMatchesCapture(t *testing.T) {
	artifacts := encoded(t, NewStatement(fixtureVersion(), fixtureFiles(), []Source{artifactsSource()}, Filters{}))
	if want := golden(t, "statement-artifacts.json"); artifacts != want {
		t.Errorf("statement with an ARTIFACTS source:\n got %s\nwant %s", artifacts, want)
	}
	if want := researchExample(t); artifacts != want {
		t.Errorf("statement against research 47's example:\n got %s\nwant %s", artifacts, want)
	}
	builds := encoded(t, NewStatement(fixtureVersion(), fixtureFiles(), []Source{artifactsSource(), buildsSource()}, Filters{}))
	if want := golden(t, "statement-builds.json"); builds != want {
		t.Errorf("statement with a BUILDS source:\n got %s\nwant %s", builds, want)
	}
}

// TestUnitBundleV2StatementShape: what the bytes must not depend on, and the
// members a caller may leave out. Properties are written by key, an absent
// list as [], an absent role as STANDALONE, the time in UTC whatever zone it
// came in, a draft as such, and an AQL query as it was sent.
func TestUnitBundleV2StatementShape(t *testing.T) {
	v := fixtureVersion()
	v.Status = model.VersionDraft
	v.Created = v.Created.In(time.FixedZone("east", 5*3600))
	files := []model.VersionFile{
		{PackageType: "npm", Path: "lib/-/lib-1.0.0.tgz", SourceRepository: "npm-local", SHA256: "aa", Size: 3, Properties: []model.Property{
			{Key: "z", Values: []string{"2", "1"}}, {Key: "a", Values: nil}, {Key: "m", Values: []string{"x"}},
		}},
		{PackageType: "generic", Path: "bare.bin", SourceRepository: "src-local", SHA256: "bb", Role: "OTHER"},
	}
	const query = `items.find({"repo":"src-local","size":{"$gt":1},"name":{"$match":"a&b<c>"}})`
	pattern, empty := "a/**", ""
	st := NewStatement(v, files, []Source{{ID: 1, Type: SourceAQL, AQL: query}}, Filters{
		Included: []Filter{{Path: &pattern}, {PackageType: &empty, SHA256: &pattern}, {}},
	})
	want := `{"_type":"https://in-toto.io/Statement/v1","subject":[` +
		`{"uri":"artifacts/npm/lib/-/lib-1.0.0.tgz","digest":{"sha256":"aa"},"annotations":{"size":3,"packageType":"npm",` +
		`"sourceRepoKey":"npm-local","artifactRole":"STANDALONE","properties":[{"key":"a","values":[]},{"key":"m","values":["x"]},{"key":"z","values":["2","1"]}]}},` +
		`{"uri":"artifacts/generic/bare.bin","digest":{"sha256":"bb"},"annotations":{"size":0,"packageType":"generic",` +
		`"sourceRepoKey":"src-local","artifactRole":"OTHER","properties":[]}}],` +
		`"predicateType":"https://jfrog.com/evidence/release-bundle/v1","predicate":{"timestamp":"2026-12-30T19:24:33.091Z",` +
		`"createdBy":"admin","serviceId":"` + fixtureInstance + `","origin":"RLM","draft":true,"sources":[` +
		`{"sourceId":1,"sourceType":"AQL","aql":` + strings.ReplaceAll(mustJSON(t, query), `\u0026`, "&") + `,"upstreamSourceIds":[]}],` +
		`"filters":{"included":[{"path":"a/**"},{"package_type":"","sha256":"a/**"},{}],"excluded":[]}}}`
	if got := encoded(t, st); got != want {
		t.Errorf("statement:\n got %s\nwant %s", got, want)
	}
	if strings.Contains(want, `\u003c`) || !strings.Contains(want, "a&b<c>") {
		t.Fatalf("the expectation escapes the query: %s", want)
	}

	bare := encoded(t, NewStatement(fixtureVersion(), nil, nil, Filters{}))
	if !strings.Contains(bare, `"subject":[],`) || !strings.Contains(bare, `"sources":[],"filters":{"included":[],"excluded":[]}`) {
		t.Errorf("a statement of nothing writes an absent list: %s", bare)
	}
	// The caller's slices are copied: a later change to them is not signed.
	sources := []Source{artifactsSource()}
	kept := NewStatement(fixtureVersion(), fixtureFiles(), sources, Filters{})
	sources[0].ID = 9
	if kept.Predicate.Sources[0].ID != 1 {
		t.Error("the statement shares its caller's sources")
	}
}

// mustJSON encodes s as a JSON string without the escaping of <, > and &.
func mustJSON(t *testing.T, s string) string {
	t.Helper()
	b, err := encode(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func allSources() []Source {
	return []Source{
		artifactsSource(),
		buildsSource(),
		{ID: 3, Type: SourceAQL, AQL: `items.find({"repo":"src-local"})`},
		{ID: 4, Type: SourceReleaseBundles, ReleaseBundles: []SourceBundle{
			{Name: "other", Version: "1", RepositoryKey: "release-bundles-v2"},
			{Name: "third", Version: "2.0", RepositoryKey: "alpha-release-bundles-v2"},
		}},
		{ID: 5, Type: SourcePackages, Packages: []SourcePackage{
			{Name: "lib", Version: "1.0.0", Type: "npm", RepositoryKey: "npm-local"},
		}},
	}
}

// TestUnitBundleV2StatementRoundTrip: ParseStatement returns what was built,
// field for field, for every source type, and a source writes the one list
// its type has, empty when it has none, under the member names of ticket
// RB-01. What is no release bundle statement is refused.
func TestUnitBundleV2StatementRoundTrip(t *testing.T) {
	for name, st := range map[string]Statement{
		"artifacts": NewStatement(fixtureVersion(), fixtureFiles(), []Source{artifactsSource()}, Filters{}),
		"builds":    NewStatement(fixtureVersion(), fixtureFiles(), []Source{artifactsSource(), buildsSource()}, Filters{}),
		"every source type": NewStatement(fixtureVersion(), fixtureFiles(), allSources(),
			Filters{Included: []Filter{{Path: new("a")}}, Excluded: []Filter{{PackageType: new("b"), PackageName: new("")}, {}}}),
		"nothing": NewStatement(fixtureVersion(), nil, nil, Filters{}),
		"empty lists": NewStatement(fixtureVersion(), nil, []Source{
			{ID: 1, Type: SourceArtifacts, Artifacts: []string{}},
			{ID: 2, Type: SourceBuilds, Builds: []SourceBuild{}},
			{ID: 3, Type: SourceReleaseBundles, ReleaseBundles: []SourceBundle{}},
			{ID: 4, Type: SourcePackages, Packages: []SourcePackage{}},
			{ID: 5, Type: SourceAQL},
		}, Filters{}),
	} {
		t.Run(name, func(t *testing.T) {
			payload, err := st.Encode()
			if err != nil {
				t.Fatal(err)
			}
			got, err := ParseStatement(payload)
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(st, got); diff != "" {
				t.Errorf("ParseStatement (-built +parsed):\n%s", diff)
			}
			again, err := got.Encode()
			if err != nil || !bytes.Equal(again, payload) {
				t.Errorf("the parsed statement encodes to other bytes: %s, %v", again, err)
			}
		})
	}

	every := encoded(t, NewStatement(fixtureVersion(), nil, allSources(), Filters{}))
	for _, want := range []string{
		`{"sourceId":3,"sourceType":"AQL","aql":"items.find({\"repo\":\"src-local\"})","upstreamSourceIds":[]}`,
		`{"sourceId":4,"sourceType":"RELEASE_BUNDLES","releaseBundles":[` +
			`{"releaseBundleName":"other","releaseBundleVersion":"1","repositoryKey":"release-bundles-v2"},` +
			`{"releaseBundleName":"third","releaseBundleVersion":"2.0","repositoryKey":"alpha-release-bundles-v2"}],"upstreamSourceIds":[]}`,
		`{"sourceId":5,"sourceType":"PACKAGES","packages":[` +
			`{"packageName":"lib","packageVersion":"1.0.0","packageType":"npm","repositoryKey":"npm-local"}],"upstreamSourceIds":[]}`,
	} {
		if !strings.Contains(every, want) {
			t.Errorf("the statement lacks %s:\n%s", want, every)
		}
	}
	emptyLists := encoded(t, NewStatement(fixtureVersion(), nil, []Source{{ID: 1, Type: SourceArtifacts}, {ID: 2, Type: SourceBuilds}}, Filters{}))
	if !strings.Contains(emptyLists, `"artifacts":[],`) || !strings.Contains(emptyLists, `"builds":[],`) {
		t.Errorf("a source without entries leaves its list out: %s", emptyLists)
	}

	valid := encoded(t, NewStatement(fixtureVersion(), fixtureFiles(), []Source{artifactsSource(), buildsSource()}, Filters{}))
	for name, payload := range map[string]string{
		"not JSON":                  "{",
		"another statement type":    strings.Replace(valid, StatementType, "https://in-toto.io/Statement/v0.1", 1),
		"another predicate type":    strings.Replace(valid, PredicateType, "https://slsa.dev/provenance/v1", 1),
		"a source of no known type": strings.Replace(valid, `"sourceType":"ARTIFACTS"`, `"sourceType":"FILES"`, 1),
		"a source that is no object": strings.Replace(valid,
			`{"sourceId":1,"sourceType":"ARTIFACTS","artifacts":[{"path":"src-local/app/a.txt"}],"upstreamSourceIds":[]}`, `7`, 1),
		"a build start in another form": strings.Replace(valid, "2026-12-30T19:20:00.000+0000", "1798658400000", 1),
	} {
		if _, err := ParseStatement([]byte(payload)); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("ParseStatement of %s = %v, want kernel.ErrInvalid", name, err)
		}
	}
	bad := NewStatement(fixtureVersion(), nil, []Source{{ID: 1, Type: "FILES"}}, Filters{})
	if _, err := bad.Encode(); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("Encode with a source of no known type = %v, want kernel.ErrInvalid", err)
	}
}

// TestUnitBundleV2StatementDocuments: the build-info documents a statement
// names are those of its BUILDS sources, each at
// builds/<build repository>/<name>/<number>-<started millis>.json, a path
// artifacts/api reads back as the build's name and number, also for a name
// that needs encoding.
func TestUnitBundleV2StatementDocuments(t *testing.T) {
	st := NewStatement(fixtureVersion(), fixtureFiles(), []Source{artifactsSource(), buildsSource()}, Filters{})
	docs := st.Documents()
	want := []Document{{Path: "builds/artifactory-build-info/example/1-1798658400000.json", SHA256: sha256Hex(fixtureDocument)}}
	if diff := cmp.Diff(want, docs); diff != "" {
		t.Fatalf("Documents (-want +got):\n%s", diff)
	}
	name, number, ok := artifactsapi.BuildOfDocument(strings.TrimPrefix(docs[0].Path, "builds/artifactory-build-info/"))
	if !ok || name != "example" || number != "1" {
		t.Errorf("BuildOfDocument(%q) = %q, %q, %v", docs[0].Path, name, number, ok)
	}

	started := time.Date(2026, 12, 30, 19, 20, 0, 5_000_000, time.FixedZone("west", -8*3600))
	encodedNames := NewStatement(fixtureVersion(), nil, []Source{
		{ID: 1, Type: SourceBuilds, Builds: []SourceBuild{
			{Name: "team/app", Number: "1.0 / rc", Repository: "proj-build-info", SHA256: "aa", Started: started},
			{Name: "it's", Number: "2", Repository: "proj-build-info", SHA256: "bb", Started: started},
		}},
		artifactsSource(),
		{ID: 3, Type: SourceBuilds, Builds: []SourceBuild{
			{Name: "example", Number: "3", Repository: "artifactory-build-info", SHA256: "cc", Started: started},
		}},
	}, Filters{})
	millis := "1798687200005"
	want = []Document{
		{Path: "builds/proj-build-info/team%2Fapp/1.0%20%2F%20rc-" + millis + ".json", SHA256: "aa"},
		{Path: "builds/proj-build-info/it%22s/2-" + millis + ".json", SHA256: "bb"},
		{Path: "builds/artifactory-build-info/example/3-" + millis + ".json", SHA256: "cc"},
	}
	if diff := cmp.Diff(want, encodedNames.Documents()); diff != "" {
		t.Fatalf("Documents with names that need encoding (-want +got):\n%s", diff)
	}
	name, number, ok = artifactsapi.BuildOfDocument("team%2Fapp/1.0%20%2F%20rc-" + millis + ".json")
	if !ok || name != "team/app" || number != "1.0 / rc" {
		t.Errorf("BuildOfDocument of the encoded path = %q, %q, %v", name, number, ok)
	}
	// The documents are the same after a round trip: the statement is the
	// only durable list of them.
	parsed, err := ParseStatement([]byte(encoded(t, encodedNames)))
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(want, parsed.Documents()); diff != "" {
		t.Errorf("Documents of the parsed statement (-want +got):\n%s", diff)
	}
	if docs := NewStatement(fixtureVersion(), fixtureFiles(), []Source{artifactsSource()}, Filters{}).Documents(); docs != nil {
		t.Errorf("Documents without a build source = %v", docs)
	}
}
