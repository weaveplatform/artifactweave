package acceptancepartition

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	gherkin "github.com/cucumber/gherkin/go/v42"
	messages "github.com/cucumber/messages/go/v34"
	"gopkg.in/yaml.v3"
)

// The workflow filters must partition actual compiled scenarios, including
// Scenario Outline examples, without losing untagged scenarios.
func TestUnitWorkflowAcceptancePartitions(t *testing.T) {
	workflow, err := os.ReadFile("../../.github/workflows/quality-gate.yml")
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Jobs map[string]struct {
			Needs           []string          `yaml:"needs"`
			If              string            `yaml:"if"`
			ContinueOnError bool              `yaml:"continue-on-error"`
			Env             map[string]string `yaml:"env"`
			Steps           []struct {
				Name            string            `yaml:"name"`
				If              string            `yaml:"if"`
				Run             string            `yaml:"run"`
				ContinueOnError bool              `yaml:"continue-on-error"`
				Env             map[string]string `yaml:"env"`
				With            map[string]string `yaml:"with"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(workflow, &parsed); err != nil {
		t.Fatal(err)
	}
	filters := map[string]struct{ step, expression string }{
		"acceptance": {
			"Acceptance features (coverage-instrumented binary)",
			"${{ needs.impact.outputs.profile == 'full' && (github.job == 'acceptance' && '" +
				fullFilters["acceptance/client-images"].core + "' || '" +
				fullFilters["acceptance/no-client-images"].core +
				"') || needs.impact.outputs.tags }}&&~@replication_provider",
		},
		"acceptance-nuget": {
			"NuGet acceptance features (coverage-instrumented binary)",
			"@nuget&&~@gradle",
		},
		"acceptance-jvm":    {"JVM recipe features (coverage-instrumented binary)", "@jvmrecipes"},
		"acceptance-gradle": {"Gradle features (informational)", "@gradle"},
		"terraform":         {"Two-instance single replication through the pinned provider", "@replication_provider"},
	}
	for job, want := range filters {
		found := false
		for _, step := range parsed.Jobs[job].Steps {
			if step.Name == want.step {
				if job == "terraform" {
					if parsed.Jobs[job].ContinueOnError || step.ContinueOnError || step.If != "" {
						t.Error("provider scenarios must run and fail their required Terraform job")
					}
					if step.Env["ARTIFACTWEAVE_GOCOVERDIR"] == "" || !strings.Contains(step.Run, "go test") ||
						!strings.Contains(step.Run, "./test/acceptance") {
						t.Error("provider partition must execute the real acceptance suite with coverage")
					}
					// make cover passes immediate artifact directories to covdata;
					// covdata ignores nested directories rather than recursing.
					if step.Env["ARTIFACTWEAVE_GOCOVERDIR"] != "${{ github.workspace }}/cover/terraform" {
						t.Error("provider counters must join the Terraform artifact's direct coverage directory")
					}
				}
				if got := step.Env["ARTIFACTWEAVE_ACCEPT_TAGS"]; got != "" {
					if got != want.expression {
						t.Errorf("%s: filter = %q, want %q", job, got, want.expression)
					}
					found = true
				}
			}
		}
		if !found {
			t.Errorf("%s: missing tagged acceptance step", job)
		}
	}
	for _, required := range []string{"acceptance", "acceptance-no-client-images", "acceptance-nuget", "acceptance-jvm", "terraform"} {
		for _, dependent := range []string{"coverage", "gate"} {
			if !contains(parsed.Jobs[dependent].Needs, required) {
				t.Errorf("%s does not require %s", dependent, required)
			}
		}
	}
	if !contains(parsed.Jobs["coverage"].Needs, "acceptance-gradle") ||
		!strings.HasPrefix(parsed.Jobs["coverage"].If, "always()") ||
		!strings.Contains(parsed.Jobs["coverage"].If, "needs.impact.outputs.profile == 'full'") {
		t.Error("full coverage must await optional Gradle and run even if it fails")
	}
	if contains(parsed.Jobs["gate"].Needs, "acceptance-gradle") {
		t.Error("informational Gradle must not be a Quality gate dependency")
	}
	for job, upload := range map[string]string{
		"acceptance":       "Upload acceptance coverage",
		"acceptance-nuget": "Upload NuGet acceptance coverage",
		"acceptance-jvm":   "Upload JVM acceptance coverage",
		"terraform":        "Upload Terraform coverage",
	} {
		found := false
		for _, step := range parsed.Jobs[job].Steps {
			if step.Name == upload {
				found = true
				if step.With["if-no-files-found"] != "error" {
					t.Errorf("%s must fail when its coverage artifact is empty", job)
				}
			}
		}
		if !found {
			t.Errorf("%s has no mandatory coverage upload", job)
		}
	}

	// The second core half runs acceptance's own steps on every full run,
	// and the coverage gate requires its artifact beside acceptance's.
	acceptance, second := parsed.Jobs["acceptance"], parsed.Jobs["acceptance-no-client-images"]
	if second.If != "needs.impact.outputs.profile == 'full'" || !contains(second.Needs, "impact") ||
		!reflect.DeepEqual(second.Steps, acceptance.Steps) || !reflect.DeepEqual(second.Env, acceptance.Env) {
		t.Error("full runs must run acceptance's steps and environment for the scenarios without client images")
	}
	// An empty string is false in a workflow expression, so the suffix must be
	// the true branch: with `acceptance && '' || suffix` both jobs upload
	// cover-accept-no-client-images and the coverage gate finds no cover-accept.
	if acceptance.Env["NATIVE_ARTIFACT_SUFFIX"] != "${{ github.job != 'acceptance' && '-no-client-images' || '' }}" {
		t.Error("the second core half must upload under its own artifact names")
	}
	merged := false
	for _, step := range parsed.Jobs["coverage"].Steps {
		if step.Name == "Merge and enforce the gate" &&
			strings.Contains(step.Run, "cover/cover-accept cover/cover-accept-no-client-images ") {
			merged = true
		}
	}
	if !merged {
		t.Error("the coverage gate must require both native acceptance legs' coverage")
	}
	imageSteps := imageStepsFromHarness(t)
	built := map[string]map[string]string{}
	for name, job := range partitionJobs {
		steps := make([]workflowStep, 0, len(parsed.Jobs[job].Steps))
		for _, step := range parsed.Jobs[job].Steps {
			steps = append(steps, workflowStep{Run: step.Run, Env: step.Env})
		}
		built[name] = builtImages(t, job, parsed.Jobs[job].Env, steps)
	}
	if len(built["acceptance/no-client-images"]) != 0 || len(built["acceptance/client-images"]) == 0 {
		t.Error("the client-image leg must build the client images and the other leg none")
	}

	paths, err := filepath.Glob("../../test/acceptance/features/*.feature")
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("no acceptance features")
	}
	id := (&messages.Incrementing{}).NewId
	counts := map[string]int{}
	for _, path := range paths {
		imageFeature, usesImage := false, false
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		doc, parseErr := gherkin.ParseGherkinDocument(file, id)
		closeErr := file.Close()
		if parseErr != nil {
			t.Fatalf("%s: %v", path, parseErr)
		}
		if closeErr != nil {
			t.Fatal(closeErr)
		}
		if doc.Feature != nil {
			for _, tag := range doc.Feature.Tags {
				imageFeature = imageFeature || tag.Name == "@client_images"
			}
		}
		for _, pickle := range gherkin.Pickles(*doc, path, id) {
			tags := map[string]bool{}
			for _, tag := range pickle.Tags {
				tags[tag.Name] = true
			}
			var selectedBy []string
			for _, name := range slices.Sorted(maps.Keys(fullFilters)) {
				if matchFilter(fullFilters[name].full(), tags) {
					selectedBy = append(selectedBy, name)
				}
			}
			switch {
			case tags["@bowerlive"] && len(selectedBy) != 0:
				t.Errorf("%s: opt-in public probe %q runs in %q", path, pickle.Name, selectedBy)
			case !tags["@bowerlive"] && len(selectedBy) != 1:
				t.Errorf("%s: scenario %q must run in exactly one full partition, runs in %q",
					path, pickle.Name, selectedBy)
			}
			needed := map[string]bool{}
			for _, step := range pickle.Steps {
				for _, image := range imageSteps {
					if variable := image.variable(step.Text); variable != "" {
						needed[variable] = true
					}
				}
			}
			usesImage = usesImage || len(needed) != 0
			// The harness waits imageWait for an image nobody is building,
			// in every example, until the package timeout (#2673).
			for _, partition := range selectedBy {
				for _, variable := range slices.Sorted(maps.Keys(needed)) {
					if _, ok := built[partition][variable]; !ok {
						t.Errorf("%s: scenario %q needs the image in %s, which %s does not build; "+
							"tag it for a partition that does", path, pickle.Name, variable, partition)
					}
				}
			}
			if strings.HasPrefix(filepath.Base(path), "nuget_") && !tags["@nuget"] {
				t.Errorf("%s: NuGet scenario %q lacks @nuget", path, pickle.Name)
			}
			if (filepath.Base(path) == "sbt.feature" || filepath.Base(path) == "system_recipes.feature") &&
				!tags["@jvmrecipes"] {
				t.Errorf("%s: JVM scenario %q lacks @jvmrecipes", path, pickle.Name)
			}
			if filepath.Base(path) == "single_replication_provider.feature" && !tags["@replication_provider"] {
				t.Errorf("%s: provider scenario %q lacks @replication_provider", path, pickle.Name)
			}
			if tags["@replication_provider"] {
				for _, required := range []string{"@replication", "@terraform", "@clients"} {
					if !tags[required] {
						t.Errorf("%s: provider scenario %q lacks %s", path, pickle.Name, required)
					}
				}
				for _, other := range []string{"@nuget", "@gradle", "@bowerlive", "@jvmrecipes"} {
					if tags[other] {
						t.Errorf("%s: provider scenario %q crosses the %s partition", path, pickle.Name, other)
					}
				}
			}
			if tags["@jvmrecipes"] {
				if !tags["@maven"] || tags["@nuget"] || tags["@gradle"] || tags["@bowerlive"] {
					t.Errorf(
						"%s: JVM recipe %q crosses partitions or lacks Maven impact selection",
						path,
						pickle.Name,
					)
				}
			}
			selected := "external"
			if len(selectedBy) == 1 {
				selected = selectedBy[0]
			}
			counts[selected]++
			if strings.HasPrefix(selected, "acceptance/") {
				for _, step := range pickle.Steps {
					lower := strings.ToLower(step.Text)
					if strings.Contains(lower, "dotnet") || strings.Contains(lower, ".net") {
						t.Errorf(
							"%s: core scenario %q uses an unprepared .NET client",
							path,
							pickle.Name,
						)
					}
				}
			}
		}
		// A stale tag would quietly move image-free scenarios into the
		// longer leg, which also waits for the image builds.
		if imageFeature && !usesImage {
			t.Errorf("%s: tagged @client_images but no scenario runs a built client image", path)
		}
	}
	for name := range fullFilters {
		if counts[name] == 0 {
			t.Errorf("%s selects no compiled scenarios", name)
		}
	}
	t.Logf(
		"compiled scenarios by partition: core with client images=%d core without=%d "+
			"NuGet=%d JVM=%d Gradle=%d provider=%d",
		counts["acceptance/client-images"],
		counts["acceptance/no-client-images"],
		counts["acceptance-nuget"],
		counts["acceptance-jvm"],
		counts["acceptance-gradle"],
		counts["terraform"],
	)
}

func contains(items []string, want string) bool {
	return slices.Contains(items, want)
}

// partitionFilter is one full-run partition's godog filter. core is the
// literal the workflow names; the acceptance job appends a shared suffix.
type partitionFilter struct {
	core, suffix string
}

func (f partitionFilter) full() string { return f.core + f.suffix }

// fullFilters are the filters the full profile runs. Every compiled scenario
// except the opt-in @bowerlive probe must match exactly one of them.
var fullFilters = map[string]partitionFilter{
	"acceptance/client-images": {
		"@client_images&&~@nuget&&~@gradle&&~@bowerlive&&~@jvmrecipes", "&&~@replication_provider",
	},
	"acceptance/no-client-images": {
		"~@client_images&&~@nuget&&~@gradle&&~@bowerlive&&~@jvmrecipes", "&&~@replication_provider",
	},
	"acceptance-nuget":  {"@nuget&&~@gradle", ""},
	"acceptance-jvm":    {"@jvmrecipes", ""},
	"acceptance-gradle": {"@gradle", ""},
	"terraform":         {"@replication_provider", ""},
}

// matchFilter applies godog v0.16's filter grammar (internal/tags): a comma
// separates alternatives, each a conjunction of && terms, and ~ negates one.
func matchFilter(filter string, tags map[string]bool) bool {
	for _, alternative := range strings.Split(filter, ",") {
		matched := alternative != ""
		for _, term := range strings.Split(alternative, "&&") {
			term = strings.TrimSpace(term)
			negated := strings.HasPrefix(term, "~")
			matched = matched && tags[strings.TrimPrefix(term, "~")] != negated
		}
		if matched {
			return true
		}
	}
	return false
}

func TestUnitMatchFilterFollowsGodog(t *testing.T) {
	tags := map[string]bool{"@a": true, "@b": true}
	for filter, want := range map[string]bool{
		"@a": true, "~@a": false, "@a&&@b": true, "@a&&~@b": false,
		"@c,@a&&@b": true, "@c,~@a": false, "~@c": true, "": false,
	} {
		if got := matchFilter(filter, tags); got != want {
			t.Errorf("matchFilter(%q) = %t, want %t", filter, got, want)
		}
	}
}

// partitionJobs names the workflow job that runs each full-run partition.
var partitionJobs = map[string]string{
	"acceptance/client-images":    "acceptance",
	"acceptance/no-client-images": "acceptance-no-client-images",
	"acceptance-nuget":            "acceptance-nuget",
	"acceptance-jvm":              "acceptance-jvm",
	"acceptance-gradle":           "acceptance-gradle",
	"terraform":                   "terraform",
}

type workflowStep struct {
	Run string
	Env map[string]string
}

var (
	dockerBuild = regexp.MustCompile(`docker build (?:--\S+ )*-t (\S+)`)
	// The native jobs build an image only when $CLIENTS names its client.
	clientGuard = regexp.MustCompile(`^if \[\[ ",\$CLIENTS," == \*,(\w+),\* \]\]; then$`)
	fullClients = regexp.MustCompile(`^\$\{\{ github\.job == 'acceptance-no-client-images' && 'none' \|\| ` +
		`needs\.impact\.outputs\.profile == 'full' && '([\w,]+)' \|\| needs\.impact\.outputs\.clients \}\}$`)
)

// builtImages returns the image variables a job's acceptance step sets,
// with the tag each names, for the images the job builds on a full run. A
// variable the job sets but does not build is absent: the two native legs
// share one environment, so the variables alone say nothing.
func builtImages(t *testing.T, job string, env map[string]string, steps []workflowStep) map[string]string {
	t.Helper()
	tags := map[string]bool{}
	variables := map[string]string{}
	for _, step := range steps {
		clients := ""
		if expression, ok := step.Env["CLIENTS"]; ok {
			match := fullClients.FindStringSubmatch(expression)
			switch {
			case match == nil:
				t.Errorf("%s: CLIENTS = %q; teach builtImages which images a full run builds", job, expression)
			case job == "acceptance-no-client-images":
				clients = ",none,"
			default:
				clients = "," + match[1] + ","
			}
		}
		lines := strings.Split(step.Run, "\n")
		for i, line := range lines {
			match := dockerBuild.FindStringSubmatch(line)
			if match == nil {
				continue
			}
			if i > 0 {
				if guard := clientGuard.FindStringSubmatch(strings.TrimSpace(lines[i-1])); guard != nil &&
					!strings.Contains(clients, ","+guard[1]+",") {
					continue
				}
			}
			tags[match[1]] = true
		}
		if step.Env["ARTIFACTWEAVE_ACCEPT_TAGS"] != "" {
			maps.Copy(variables, env)
			maps.Copy(variables, step.Env)
		}
	}
	for variable, tag := range variables {
		if !strings.HasPrefix(variable, "ARTIFACTWEAVE_") || !strings.HasSuffix(variable, "_IMAGE") || !tags[tag] {
			delete(variables, variable)
		}
	}
	return variables
}

// imageStep is a step text that waits for or runs a client image a job
// builds. fixed names the image variable; without it the first capture is a
// client name that clients maps to its variable.
type imageStep struct {
	pattern *regexp.Regexp
	fixed   string
	clients map[string]string
}

// variable returns the image variable the step text needs, or "".
func (s imageStep) variable(text string) string {
	match := s.pattern.FindStringSubmatch(text)
	if match == nil {
		return ""
	}
	if s.fixed != "" {
		return s.fixed
	}
	// A name outside clientImages is another file's step, such as sbt's.
	return s.clients[match[1]]
}

// imageStepsFromHarness returns the steps that need a client image some job
// builds. It fails when a harness file reads an image variable, or waits for
// an image through clientReachable, without a step in this reviewed list, so
// a new image consumer must name its step here before the guard can trust
// the partition. Every file names at least one step: a file excused as
// running in one partition only is how #2673 passed this test.
func imageStepsFromHarness(t *testing.T) []imageStep {
	t.Helper()
	reviewed := map[string]map[string]string{
		"client_steps_test.go":             {`^the (.+) client can reach the registry$`: ""},
		"jetbrains_steps_test.go":          {`^I install the JetBrains fixture plugin with a fresh IDE profile`: "ARTIFACTWEAVE_JETBRAINS_IMAGE"},
		"pub_steps_test.go":                {`^the Dart client uses pub repository `: "ARTIFACTWEAVE_DART_IMAGE"},
		"puppet_steps_test.go":             {`^I install Puppet module `: "ARTIFACTWEAVE_PUPPET_IMAGE"},
		"replication_native_steps_test.go": {`^a fresh native Maven consumer resolves`: "ARTIFACTWEAVE_MAVEN_IMAGE"},
		"sbt_steps_test.go":                {`^the sbt client can reach the registry$`: "ARTIFACTWEAVE_SBT_IMAGE"},
		"system_recipe_steps_test.go":      {`^the JVM recipe client image is available$`: "ARTIFACTWEAVE_MAVEN_IMAGE"},
	}
	reads := regexp.MustCompile(`os\.Getenv\(("ARTIFACTWEAVE_\w+_IMAGE"|clientImages\[)|\.clientReachable\(`)
	clientImage := regexp.MustCompile(`"([^"]+)":\s+"(ARTIFACTWEAVE_\w+_IMAGE)"`)
	sources, err := filepath.Glob("../../test/acceptance/*.go")
	if err != nil {
		t.Fatal(err)
	}
	clients := map[string]string{}
	var patterns []imageStep
	seen := map[string]bool{}
	for _, source := range sources {
		data, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		if !reads.Match(data) {
			continue
		}
		name := filepath.Base(source)
		steps := reviewed[name]
		if len(steps) == 0 {
			t.Errorf("%s reads or waits for a client image; add its image steps to imageStepsFromHarness", source)
		}
		seen[name] = true
		if name == "client_steps_test.go" {
			for _, match := range clientImage.FindAllSubmatch(data, -1) {
				clients[string(match[1])] = string(match[2])
			}
			if len(clients) == 0 {
				t.Errorf("%s: no clientImages entry found", source)
			}
		}
		for step, variable := range steps {
			patterns = append(patterns, imageStep{regexp.MustCompile(step), variable, clients})
		}
	}
	for name := range reviewed {
		if !seen[name] {
			t.Errorf("test/acceptance/%s no longer reads a client image; drop it from imageStepsFromHarness", name)
		}
	}
	return patterns
}
