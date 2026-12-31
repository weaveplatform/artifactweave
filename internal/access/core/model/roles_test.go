package model

import (
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/api"
)

func TestUnitGlobalRoleVocabulary(t *testing.T) {
	if len(GlobalRoleActions) != 25 || !IsGlobalRoleAction("READ_POLICIES_SECURITY") ||
		IsGlobalRoleAction("MANAGE_MEMBERS") {
		t.Fatalf("the global vocabulary has the 25 global actions only")
	}
}

func TestUnitBuiltinGlobalRoles(t *testing.T) {
	all := BuiltinGlobalRoles()
	if len(all) != 6 || all[0].Name != "Project Admin" || all[0].Type != RoleAdmin {
		t.Fatalf("built-ins %v", all)
	}
	for _, r := range all {
		if r.Type != RoleAdmin && r.Type != RolePredefined || r.Editable() {
			t.Errorf("%s is %s and editable=%v", r.Name, r.Type, r.Editable())
		}
		for _, a := range r.Actions {
			if !IsGlobalRoleAction(a) {
				t.Errorf("%s grants %s, outside the vocabulary", r.Name, a)
			}
		}
		for _, e := range r.Environments {
			if !IsBuiltinEnvironment(e) {
				t.Errorf("%s applies to %s, not a built-in environment", r.Name, e)
			}
		}
	}
	// Callers get copies.
	all[1].Actions[0] = "CHANGED"
	if r, ok := BuiltinGlobalRole(all[1].Name); !ok || r.Actions[0] == "CHANGED" {
		t.Fatalf("BuiltinGlobalRoles shares its lists: %v", r.Actions)
	}
	if _, ok := BuiltinGlobalRole("ci"); ok {
		t.Fatal("ci is not built in")
	}
}

func TestUnitEnvironmentNames(t *testing.T) {
	if !IsBuiltinEnvironment("dev") || !IsBuiltinEnvironment("PROD") || IsBuiltinEnvironment("QA") {
		t.Fatal("built-in environments compare without regard to case")
	}
	for name, ok := range map[string]bool{
		"QA": true, "stage_2-b": true, "": false, "no spaces": false, "é": false,
		"12345678901234567890123456789012": true, "123456789012345678901234567890123": false,
	} {
		if ValidEnvironmentName(name) != ok {
			t.Errorf("ValidEnvironmentName(%q) != %v", name, ok)
		}
	}
}

func TestUnitRoleActions(t *testing.T) {
	actions := []string{
		"READ_REPOSITORY",
		"DELETE_OVERWRITE_REPOSITORY",
		"DEPLOY_BUILD",
		"TRIGGER_PIPELINE",
	}
	if got := RoleActions(actions, api.ResourceArtifact); got != api.ActionRead|api.ActionDelete {
		t.Errorf("artifact actions %v", got)
	}
	if got := RoleActions(actions, api.ResourceBuild); got != api.ActionWrite {
		t.Errorf("build actions %v", got)
	}
	admin, _ := BuiltinGlobalRole("Project Admin")
	want := api.ActionRead | api.ActionAnnotate | api.ActionWrite | api.ActionDelete | api.ActionScan
	if got := RoleActions(admin.Actions, api.ResourceArtifact); got != want {
		t.Errorf("Project Admin on artifacts %v, want %v", got, want)
	}
	// Project Admin holds the five release bundle actions that grant
	// something; the sixth, for Xray's data, grants nothing before P26.
	bundle := api.ActionRead | api.ActionAnnotate | api.ActionWrite | api.ActionExecute | api.ActionDelete
	if got := RoleActions(slices.Clone(admin.Actions), api.ResourceReleaseBundle); got != bundle {
		t.Errorf("Project Admin on release bundles %v, want %v", got, bundle)
	}
	for name, want := range map[string]api.Actions{
		"READ_RELEASE_BUNDLE":           api.ActionRead,
		"ANNOTATE_RELEASE_BUNDLE":       api.ActionAnnotate,
		"CREATE_RELEASE_BUNDLE":         api.ActionWrite,
		"DISTRIBUTE_RELEASE_BUNDLE":     api.ActionExecute,
		"DELETE_RELEASE_BUNDLE":         api.ActionDelete,
		"MANAGE_XRAY_MD_RELEASE_BUNDLE": 0,
	} {
		if got := RoleActions([]string{name}, api.ResourceReleaseBundle); got != want {
			t.Errorf("%s on release bundles %v, want %v", name, got, want)
		}
		for _, other := range []api.ResourceType{api.ResourceArtifact, api.ResourceBuild} {
			if got := RoleActions([]string{name}, other); got != 0 {
				t.Errorf("%s on %s %v, want nothing", name, other, got)
			}
		}
	}
	if got := RoleActions(actions, api.ResourceReleaseBundle); got != 0 {
		t.Errorf("repository and build actions on release bundles %v", got)
	}
}

// Developer follows JFrog's one published example: Read and Write in DEV and
// PROD, so artifacts are read, annotated and deployed but not deleted.
func TestUnitDeveloperDefault(t *testing.T) {
	dev, ok := BuiltinGlobalRole("Developer")
	if !ok || !slices.Equal(dev.Environments, []string{api.EnvironmentDev, api.EnvironmentProd}) {
		t.Fatalf("Developer %+v", dev)
	}
	if got := RoleActions(
		dev.Actions,
		api.ResourceArtifact,
	); got != api.ActionRead|api.ActionAnnotate|api.ActionWrite {
		t.Errorf("Developer on artifacts %v", got)
	}
	if got := RoleActions(
		dev.Actions,
		api.ResourceBuild,
	); got != api.ActionRead|api.ActionAnnotate|api.ActionWrite {
		t.Errorf("Developer on builds %v", got)
	}
}
