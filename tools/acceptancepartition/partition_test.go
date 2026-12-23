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
	if acceptance.Env["NATIVE_ARTIFACT_SUFFIX"] != "${{ github.job == 'acceptance' && '' || '-no-client-images' }}" {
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
			needsImage := false
			for _, step := range pickle.Steps {
				for _, pattern := range imageSteps {
					needsImage = needsImage || pattern.MatchString(step.Text)
				}
			}
			usesImage = usesImage || needsImage
			if needsImage && slices.Contains(selectedBy, "acceptance/no-client-images") {
				t.Errorf("%s: scenario %q runs a built client image but lacks @client_images, "+
					"so it runs in the leg that builds none", path, pickle.Name)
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

// imageStepsFromHarness returns the step texts that run a client image the
// acceptance job builds. It fails when a harness file reads an image variable
// that this reviewed list does not account for, so a new image consumer must
// name its step here before the guard can trust the partition.
func imageStepsFromHarness(t *testing.T) []*regexp.Regexp {
	t.Helper()
	// The JVM-only owners run in acceptance-jvm, which builds its own images.
	reviewed := map[string][]string{
		"client_steps_test.go":             {`^the (.+) client can reach the registry$`},
		"jetbrains_steps_test.go":          {`^I install the JetBrains fixture plugin with a fresh IDE profile`},
		"replication_native_steps_test.go": {`^a fresh native Maven consumer resolves`},
		"sbt_steps_test.go":                nil,
		"system_recipe_steps_test.go":      nil,
	}
	reads := regexp.MustCompile(`os\.Getenv\(("ARTIFACTWEAVE_\w+_IMAGE"|clientImages\[)`)
	sources, err := filepath.Glob("../../test/acceptance/*.go")
	if err != nil {
		t.Fatal(err)
	}
	var patterns []*regexp.Regexp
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
		steps, ok := reviewed[name]
		if !ok {
			t.Errorf("%s reads a client image variable; add its image steps to imageStepsFromHarness", source)
		}
		seen[name] = true
		for _, step := range steps {
			patterns = append(patterns, regexp.MustCompile(step))
		}
	}
	for name := range reviewed {
		if !seen[name] {
			t.Errorf("test/acceptance/%s no longer reads a client image; drop it from imageStepsFromHarness", name)
		}
	}
	return patterns
}
