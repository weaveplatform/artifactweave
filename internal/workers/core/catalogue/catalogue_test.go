package catalogue_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/workers/core/catalogue"
)

// TestUnitCatalogueSize: 43 canonical actions, sorted and unique, each with a
// description, its request type, parseable sample input, sample code that
// exports the worker function and type definitions that declare its request
// and response.
func TestUnitCatalogueSize(t *testing.T) {
	all := catalogue.All()
	if len(all) != 43 {
		t.Fatalf("%d actions, want 43", len(all))
	}
	names := catalogue.Names()
	if !slices.IsSorted(names) || len(slices.Compact(slices.Clone(names))) != 43 {
		t.Fatalf("names not sorted and unique: %v", names)
	}
	for i, a := range all {
		if a.Name != names[i] {
			t.Fatalf("All()[%d] = %s, Names()[%d] = %s", i, a.Name, i, names[i])
		}
		response := strings.TrimSuffix(a.RequestType, "Request") + "Response"
		switch {
		case a.Description == "":
			t.Errorf("%s has no description", a.Name)
		case !json.Valid([]byte(a.SamplePayload)):
			t.Errorf("%s: sample payload is not JSON: %s", a.Name, a.SamplePayload)
		case !strings.Contains(a.SampleCode, "export default async function worker(context: PlatformContext, data: "+a.RequestType+")"):
			t.Errorf("%s: sample code does not export a worker of %s:\n%s", a.Name, a.RequestType, a.SampleCode)
		case !declares(a.TypesDefinitions, a.RequestType) || !declares(a.TypesDefinitions, response):
			t.Errorf("%s: types do not declare %s and %s:\n%s", a.Name, a.RequestType, response, a.TypesDefinitions)
		case a.WikiURL != "":
			t.Errorf("%s: wikiUrl %q", a.Name, a.WikiURL)
		}
	}
	// All is the caller's to change.
	all[0].Name = "CHANGED"
	if catalogue.All()[0].Name == "CHANGED" {
		t.Fatal("All shares its slice")
	}
}

// declares reports whether types declares name as an interface, enum or type.
func declares(types, name string) bool {
	return regexp.MustCompile(`(?m)^(interface|enum|type) ` + name + `\b`).MatchString(types)
}

// TestUnitCatalogueAliases: the four reference-only names resolve to the
// actions they stand for, are not listed, are each a spelling of their
// action, and an unknown or lower-case name is refused.
func TestUnitCatalogueAliases(t *testing.T) {
	for alias, want := range map[string]string{
		"AFTER_SAVE":                          "AFTER_CREATE",
		"BEFORE_UPLOAD_REQUEST":               "BEFORE_UPLOAD",
		"BEFORE_REMOTE_INFO_REQUEST":          "BEFORE_REMOTE_INFO",
		"AFTER_WORKLOAD_STATE_CHANGE_REQUEST": "AFTER_WORKLOAD_STATE_CHANGE",
	} {
		got, ok := catalogue.Canonical(alias)
		a, found := catalogue.Lookup(alias)
		if !ok || got != want || !found || a.Name != want {
			t.Errorf("%s: Canonical %q %t, Lookup %q %t; want %s", alias, got, ok, a.Name, found, want)
		}
		if slices.Contains(catalogue.Names(), alias) {
			t.Errorf("alias %s is listed", alias)
		}
		if got := catalogue.Spellings(want); !slices.Equal(got, []string{want, alias}) {
			t.Errorf("Spellings(%s) = %v, want it and %s", want, got, alias)
		}
	}
	if got := catalogue.Spellings("BEFORE_DOWNLOAD"); !slices.Equal(got, []string{"BEFORE_DOWNLOAD"}) {
		t.Errorf("Spellings(BEFORE_DOWNLOAD) = %v", got)
	}
	if got, ok := catalogue.Canonical("BEFORE_DOWNLOAD"); !ok || got != "BEFORE_DOWNLOAD" {
		t.Errorf("Canonical(BEFORE_DOWNLOAD) = %q %t", got, ok)
	}
	for _, name := range []string{"", "before_download", "BEFORE_EVERYTHING"} {
		if _, ok := catalogue.Canonical(name); ok {
			t.Errorf("Canonical(%q) accepted", name)
		}
		if _, ok := catalogue.Lookup(name); ok {
			t.Errorf("Lookup(%q) accepted", name)
		}
	}
}

// TestUnitCatalogueFilterFacts holds each action's filter type, whether it is
// mandatory, and whether it is async to the ticket's statement of them,
// written out here rather than derived as actions.go derives them.
func TestUnitCatalogueFilterFacts(t *testing.T) {
	mandatoryRepo := []string{
		"AFTER_CREATE", "AFTER_DOWNLOAD", "AFTER_MOVE", "AFTER_PROPERTY_CREATE", "AFTER_PROPERTY_DELETE",
		"BEFORE_CREATE", "BEFORE_DELETE", "BEFORE_DOWNLOAD", "BEFORE_MOVE", "BEFORE_PROPERTY_CREATE",
		"BEFORE_PROPERTY_DELETE", "BEFORE_REMOTE_INFO", "BEFORE_REPO_CREATE", "BEFORE_UPLOAD",
	}
	noFilter := []string{
		"AFTER_BUILD_INFO_SAVE", "AFTER_WORKLOAD_STATE_CHANGE", "BEFORE_CREATE_TOKEN", "BEFORE_REVOKE_TOKEN",
		"BEFORE_TOKEN_EXPIRY", "GENERIC_EVENT",
	}
	async := []string{
		"AFTER_BUILD_INFO_SAVE", "AFTER_COPY", "AFTER_CREATE", "AFTER_DELETE", "AFTER_DOWNLOAD",
		"AFTER_DOWNLOAD_ERROR", "AFTER_MOVE", "AFTER_PROPERTY_CREATE", "AFTER_PROPERTY_DELETE",
		"AFTER_REMOTE_DOWNLOAD", "AFTER_REPO_CREATE", "AFTER_REPO_DELETE", "AFTER_REPO_UPDATE",
		"AFTER_WORKLOAD_STATE_CHANGE", "BEFORE_TOKEN_EXPIRY", "SCHEDULED_EVENT",
	}
	optionalRepo := 0
	for _, a := range catalogue.All() {
		wantType, wantMandatory := catalogue.FilterRepo, false
		switch {
		case a.Name == "SCHEDULED_EVENT":
			wantType, wantMandatory = catalogue.FilterSchedule, true
		case slices.Contains(mandatoryRepo, a.Name):
			wantMandatory = true
		case slices.Contains(noFilter, a.Name):
			wantType = catalogue.FilterNone
		default:
			optionalRepo++
			if a.Application != catalogue.Artifactory {
				t.Errorf("%s (%s) has an optional FILTER_REPO outside artifactory", a.Name, a.Application)
			}
		}
		if a.FilterType != wantType || a.MandatoryFilter != wantMandatory {
			t.Errorf("%s: filter %q mandatory %t, want %q %t",
				a.Name, a.FilterType, a.MandatoryFilter, wantType, wantMandatory)
		}
		if a.Async != slices.Contains(async, a.Name) {
			t.Errorf("%s: async %t", a.Name, a.Async)
		}
	}
	// 43 = 14 mandatory FILTER_REPO + 1 SCHEDULE + 6 without a filter + 22.
	if optionalRepo != 22 {
		t.Errorf("%d actions take an optional FILTER_REPO, want 22", optionalRepo)
	}
}

// TestUnitCatalogueProjectSupport: the actions a project administrator sees,
// those with supportProjects, are the artifactory and worker ones; the
// access and runtime ones are for platform administrators alone.
func TestUnitCatalogueProjectSupport(t *testing.T) {
	apps := map[catalogue.Application]int{}
	for _, a := range catalogue.All() {
		apps[a.Application]++
		want := a.Application == catalogue.Artifactory || a.Application == catalogue.Worker
		if a.SupportProjects != want {
			t.Errorf("%s (%s): supportProjects %t", a.Name, a.Application, a.SupportProjects)
		}
	}
	want := map[catalogue.Application]int{
		catalogue.Artifactory: 37, catalogue.Access: 3, catalogue.Runtime: 1, catalogue.Worker: 2,
	}
	for app, n := range want {
		if apps[app] != n {
			t.Errorf("%d %s actions, want %d", apps[app], app, n)
		}
	}
}

// TestUnitCatalogueStatuses: the before-actions name their statuses with the
// family baseline rule 8 gives them, numbered PROCEED = 1, STOP = 2, WARN =
// 3 in their enum; the others have none. BEFORE_TOKEN_EXPIRY, though named
// as a before-action, returns a message only (HOOK-08).
func TestUnitCatalogueStatuses(t *testing.T) {
	families := map[string]string{
		"BEFORE_DOWNLOAD": "DOWNLOAD", "BEFORE_UPLOAD": "UPLOAD", "BEFORE_DELETE": "BEFORE_DELETE",
		"BEFORE_PROPERTY_CREATE": "BEFORE_PROPERTY_CREATE", "BEFORE_PROPERTY_DELETE": "BEFORE_PROPERTY_DELETE",
		"BEFORE_REPO_CREATE": "BEFORE_REPO_CREATE", "BEFORE_REPO_UPDATE": "BEFORE_REPO_UPDATE",
		"BEFORE_REPO_DELETE": "BEFORE_REPO_DELETE", "BEFORE_CREATE_TOKEN": "CREATE_TOKEN",
		"BEFORE_REVOKE_TOKEN": "REVOKE_TOKEN",
	}
	for _, a := range catalogue.All() {
		before := (strings.HasPrefix(a.Name, "BEFORE_") || strings.HasPrefix(a.Name, "ALT_")) &&
			a.Name != "BEFORE_TOKEN_EXPIRY"
		if !before {
			if a.Statuses() != nil || a.Result == catalogue.ResultStatus {
				t.Errorf("%s: statuses %v", a.Name, a.Statuses())
			}
			continue
		}
		prefix := ""
		if family, ok := families[a.Name]; ok {
			prefix = family + "_"
		}
		want := []string{prefix + "PROCEED", prefix + "STOP", prefix + "WARN"}
		if !slices.Equal(a.Statuses(), want) {
			t.Errorf("%s: statuses %v, want %v", a.Name, a.Statuses(), want)
		}
		for i, s := range want {
			if !regexp.MustCompile(`(?m)^  ` + s + ` = ` + string(rune('1'+i)) + `,$`).MatchString(a.TypesDefinitions) {
				t.Errorf("%s: types do not number %s %d:\n%s", a.Name, s, i+1, a.TypesDefinitions)
			}
		}
	}
	generic, _ := catalogue.Lookup("GENERIC_EVENT")
	scheduled, _ := catalogue.Lookup("SCHEDULED_EVENT")
	if generic.Result != catalogue.ResultFree || scheduled.Result != catalogue.ResultMessage {
		t.Errorf("results: GENERIC_EVENT %d, SCHEDULED_EVENT %d", generic.Result, scheduled.Result)
	}
}

// captured is the part of a captured document the catalogue is held to.
type captured struct {
	Action struct {
		Application string `json:"application"`
		Name        string `json:"name"`
	} `json:"action"`
	Description          string `json:"description"`
	SamplePayload        string `json:"samplePayload"`
	SampleCode           string `json:"sampleCode"`
	TypesDefinitions     string `json:"typesDefinitions"`
	FilterType           string `json:"filterType"`
	MandatoryFilter      bool   `json:"mandatoryFilter"`
	Async                bool   `json:"async"`
	SupportProjects      bool   `json:"supportProjects"`
	ExecutionRequestType string `json:"executionRequestType"`
}

func capturedDocuments(t *testing.T) []captured {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("testdata", "jfrog-actions", "*.json"))
	if err != nil || len(files) != 16 {
		t.Fatalf("%d captured documents (%v), want 16", len(files), err)
	}
	out := make([]captured, 0, len(files))
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var doc captured
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		out = append(out, doc)
	}
	return out
}

// TestUnitCatalogueMatchesCapturedDocuments: the 16 actions the client
// captured agree with the catalogue on application, filter type, mandatory
// filter, async, project support and request type. A member a captured
// document leaves out reads as false or empty, as the client reads it.
func TestUnitCatalogueMatchesCapturedDocuments(t *testing.T) {
	for _, doc := range capturedDocuments(t) {
		a, ok := catalogue.Lookup(doc.Action.Name)
		switch {
		case !ok || a.Name != doc.Action.Name:
			t.Errorf("%s is not a listed action", doc.Action.Name)
		case string(a.Application) != doc.Action.Application,
			string(a.FilterType) != doc.FilterType,
			a.MandatoryFilter != doc.MandatoryFilter,
			a.Async != doc.Async,
			a.SupportProjects != doc.SupportProjects,
			a.ExecutionRequestType != doc.ExecutionRequestType:
			t.Errorf("%s: catalogue %s %q %t %t %t %q, captured %s %q %t %t %t %q", a.Name,
				a.Application, a.FilterType, a.MandatoryFilter, a.Async, a.SupportProjects, a.ExecutionRequestType,
				doc.Action.Application, doc.FilterType, doc.MandatoryFilter, doc.Async, doc.SupportProjects,
				doc.ExecutionRequestType)
		}
	}
}

// docComment finds the text of a TypeScript doc comment.
var docComment = regexp.MustCompile(`/\*\*\s*(.*?)\s*\*/`)

// TestUnitSamplesAreOurOwn: no action's sample payload, sample code, type
// definitions or description equals the captured document's, and none of
// the captured type definitions' comments, sample code lines or
// descriptions appears in any catalogue text. Member names are the wire
// contract and are shared on purpose; the prose around them is ours.
func TestUnitSamplesAreOurOwn(t *testing.T) {
	var ours strings.Builder
	for _, a := range catalogue.All() {
		ours.WriteString(a.Description + "\n" + a.SamplePayload + "\n" + a.SampleCode + "\n" + a.TypesDefinitions + "\n")
	}
	text := ours.String()
	for _, doc := range capturedDocuments(t) {
		a, _ := catalogue.Lookup(doc.Action.Name)
		if a.SamplePayload == doc.SamplePayload || a.SampleCode == doc.SampleCode ||
			a.TypesDefinitions == doc.TypesDefinitions || a.Description == doc.Description {
			t.Errorf("%s: a sample, the code, the types or the description equals JFrog's", a.Name)
		}
		var theirs []string
		for _, m := range docComment.FindAllStringSubmatch(doc.TypesDefinitions, -1) {
			theirs = append(theirs, m[1])
		}
		for line := range strings.SplitSeq(doc.SampleCode, "\n") {
			theirs = append(theirs, strings.TrimSpace(line))
		}
		theirs = append(theirs, doc.Description, strings.TrimSpace(doc.SamplePayload))
		for _, s := range theirs {
			// Short lines are punctuation and keywords any worker has:
			// "};", "try {", "return {".
			if len(s) >= 24 && strings.Contains(text, s) {
				t.Errorf("%s: the catalogue repeats JFrog's text %q", a.Name, s)
			}
		}
	}
}

// TestUnitCatalogueReplicationPayloads: the five replication actions share
// JFrog's one payload (workers code samples, 7.x, the Before * Replication
// samples): metadata {repoPath, repoType}, userContext and targetInfo
// {instanceUrl, repoKey}, with no properties or counts (HOOK-12).
func TestUnitCatalogueReplicationPayloads(t *testing.T) {
	keys := func(m map[string]any) []string {
		out := make([]string, 0, len(m))
		for k := range m {
			out = append(out, k)
		}
		slices.Sort(out)
		return out
	}
	for _, name := range []string{
		"BEFORE_DELETE_REPLICATION", "BEFORE_DIRECTORY_REPLICATION", "BEFORE_FILE_REPLICATION",
		"BEFORE_PROPERTY_REPLICATION", "BEFORE_STATISTICS_REPLICATION",
	} {
		a, _ := catalogue.Lookup(name)
		var sample map[string]any
		if err := json.Unmarshal([]byte(a.SamplePayload), &sample); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		metadata, _ := sample["metadata"].(map[string]any)
		target, _ := sample["targetInfo"].(map[string]any)
		if got := strings.Join(keys(sample), ","); got != "metadata,targetInfo,userContext" ||
			strings.Join(keys(metadata), ",") != "repoPath,repoType" ||
			strings.Join(keys(target), ",") != "instanceUrl,repoKey" {
			t.Errorf("%s: sample %s", name, a.SamplePayload)
		}
		if !strings.Contains(a.TypesDefinitions, "targetInfo: TargetInfo") {
			t.Errorf("%s: types\n%s", name, a.TypesDefinitions)
		}
	}
}
