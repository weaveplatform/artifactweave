package capabilityinventory

import "testing"

const (
	// scenarioTF and checkerPath are the fixture's one Terraform scenario
	// file and per-scenario checker.
	scenarioTF  = "deploy/artifactweave/terraform/fixture/main.tf"
	checkerPath = "test/terraform/check-fixture.py"
	npmResource = "jfrog/artifactory/resource/artifactory_local_npm_repository"
	reposData   = "jfrog/artifactory/data/artifactory_repositories"
)

// providerRow returns a delivered provider-resource row proved by the
// fixture's scenario, with the fixture's checker.
func providerRow(subject string) Row {
	return Row{
		Subject:  subject,
		Schema:   SchemaPresent,
		Runtime:  RuntimeDelivered,
		Evidence: []Evidence{{Path: scenarioTF, Anchor: `resource "artifactory_local_npm_repository"`}},
		Attrs:    map[string]string{"checker": checkerPath},
	}
}

// TestUnitProviderRowRules holds the provider-resource rules to a valid file
// and to the faults TestUnitValidateRejects does not show.
func TestUnitProviderRowRules(t *testing.T) {
	valid := func(f *fixture) {
		f.addRow(providerKind, providerRow(npmResource))
		f.addRow(providerKind, Row{
			Subject:  reposData,
			Schema:   SchemaPresent,
			Runtime:  RuntimeDelivered,
			Evidence: []Evidence{{Path: scenarioTF, Anchor: `data "artifactory_repositories"`}},
		})
		f.addRow(providerKind, Row{
			Subject: "jfrog/artifactory/data/artifactory_local_npm_repository",
			Schema:  SchemaPresent,
			Runtime: RuntimePartial,
			Gap:     gapFormat,
			Attrs:   map[string]string{"resource": npmResource, "deprecated": "true"},
		})
		f.addRow(providerKind, Row{Subject: "jfrog/xray", Schema: SchemaAbsent, Runtime: RuntimeAbsent, Gap: gapOpen})
		// A provider gap's acceptance test may be a Terraform scenario.
		f.gap(gapOpen).Acceptance = Acceptance{
			Path:   "deploy/artifactweave/terraform/xray/main.tf",
			Anchor: `resource "xray_watch"`,
			Proves: "The pinned jfrog/xray provider applies a watch.",
		}
	}
	f := validFixture()
	valid(f)
	root, dir := f.write(t)
	if got := problems(t, dir, root, listedStub); len(got) != 0 {
		t.Fatalf("a valid provider-resources file: %q", got)
	}

	for _, tc := range []struct {
		name   string
		mutate func(f *fixture)
		want   string
	}{
		{
			name: "a resource attribute naming no row",
			mutate: func(f *fixture) {
				f.row(&f.extra[0], "jfrog/artifactory/data/artifactory_local_npm_repository").Attrs["resource"] = "jfrog/artifactory/resource/x"
			},
			want: `attribute resource "jfrog/artifactory/resource/x" names no resource row`,
		},
		{
			name: "an anchor that is not the row's own block",
			mutate: func(f *fixture) {
				f.row(&f.extra[0], reposData).Evidence[0].Anchor = `resource "artifactory_local_npm_repository"`
			},
			want: reposData + `: evidence anchor "resource \"artifactory_local_npm_repository\"" is not data "artifactory_repositories", the row's own block`,
		},
		{
			name: "a Terraform anchor of another form",
			mutate: func(f *fixture) {
				f.row(&f.extra[0], npmResource).Evidence[0].Anchor = "artifactory_local_npm_repository"
			},
			want: `anchor "artifactory_local_npm_repository" is not resource "<type>" or data "<type>"`,
		},
		{
			name: "a checker that does not exist",
			mutate: func(f *fixture) {
				f.row(&f.extra[0], npmResource).Attrs["checker"] = "test/terraform/check-missing.py"
			},
			want: `attribute checker "test/terraform/check-missing.py" is not an existing test/terraform/check-*.py`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := validFixture()
			valid(f)
			tc.mutate(f)
			root, dir := f.write(t)
			if got := problems(t, dir, root, listedStub); !containing(got, tc.want) {
				t.Errorf("problems %q; want one containing %q", got, tc.want)
			}
		})
	}
}
