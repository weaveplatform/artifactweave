package lifecycleproof

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// importedPlan is what terraform show -json holds of the plan after the
// import, with every attribute of the project that the comparison must skip
// present and equal.
func importedPlan() (plan, project map[string]any) {
	same := func() map[string]any {
		return map[string]any{
			"key": "tflc", "display_name": "Lifecycle reference", "max_storage_in_gibibytes": -1, "member": []any{},
			"admin_privileges": []any{map[string]any{"manage_members": true}},
		}
	}
	before, after := same(), same()
	before["id"], before["repos"], after["repos"] = "tflc", []any{"tflc-build-info"}, nil
	for _, name := range []string{"role", "user", "group", "repository"} {
		before["use_project_"+name+"_resource"], after["use_project_"+name+"_resource"] = nil, true
	}
	project = map[string]any{
		"actions": []string{"update"}, "before": before, "after": after,
		"after_unknown": map[string]any{"id": true, "admin_privileges": []any{map[string]any{}}, "member": []any{}},
	}
	changes := []any{map[string]any{"address": "project.lifecycle", "change": project}}
	for _, address := range []string{
		"platform_lifecycle.project", "platform_lifecycle_stage.global",
		"platform_lifecycle_stage.project", "platform_lifecycle_stage.spare",
	} {
		changes = append(changes, map[string]any{"address": address, "change": map[string]any{"actions": []string{"no-op"}}})
	}
	return map[string]any{"resource_changes": changes}, project
}

func TestUnitImportPlanAllowsOnlyTheProvidersOwnDifferences(t *testing.T) {
	fixture, _ := revision(2)
	path := write(t, fixture)
	plan, _ := importedPlan()
	if err := ImportPlan(path, write(t, plan)); err != nil {
		t.Fatalf("the plan of the pinned provider: %v", err)
	}

	part := func(project map[string]any, name string) map[string]any { return project[name].(map[string]any) }
	for name, change := range map[string]func(plan, project map[string]any){
		"a server value that reads back wrongly": func(_, p map[string]any) { part(p, "before")["display_name"] = "Other" },
		"a nested value that differs": func(_, p map[string]any) {
			part(p, "before")["admin_privileges"] = []any{map[string]any{"manage_members": false}}
		},
		"another repository in the project": func(_, p map[string]any) {
			part(p, "before")["repos"] = []any{"tflc-build-info", "tflc-other"}
		},
		"no repository":                 func(_, p map[string]any) { part(p, "before")["repos"] = nil },
		"a switch that is imported":     func(_, p map[string]any) { part(p, "before")["use_project_role_resource"] = true },
		"a switch that is imported off": func(_, p map[string]any) { part(p, "before")["use_project_role_resource"] = false },
		"another id":                    func(_, p map[string]any) { part(p, "before")["id"] = "other" },
		"an unknown nested value": func(_, p map[string]any) {
			part(p, "after_unknown")["admin_privileges"] = []any{map[string]any{"manage_members": true}}
		},
		"a replacement":  func(_, p map[string]any) { p["actions"] = []string{"delete", "create"} },
		"no update":      func(_, p map[string]any) { p["actions"] = []string{"no-op"} },
		"a missing one":  func(plan, _ map[string]any) { plan["resource_changes"] = plan["resource_changes"].([]any)[:4] },
		"a planned none": func(plan, _ map[string]any) { plan["resource_changes"] = nil },
		"a stage that changes": func(plan, _ map[string]any) {
			stage := plan["resource_changes"].([]any)[2].(map[string]any)
			stage["change"] = map[string]any{"actions": []string{"update"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			plan, project := importedPlan()
			change(plan, project)
			if err := ImportPlan(path, write(t, plan)); !errors.Is(err, errImportPlan) {
				t.Fatalf("ImportPlan = %v, want errImportPlan", err)
			}
		})
	}
}

func TestUnitImportPlanRefusesBadInputs(t *testing.T) {
	fixture, _ := revision(2)
	good, missing := write(t, fixture), filepath.Join(t.TempDir(), "none.json")
	plan, _ := importedPlan()
	if err := ImportPlan(missing, write(t, plan)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("without a fixture: %v", err)
	}
	if err := ImportPlan(good, missing); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("without a plan: %v", err)
	}
	if err := ImportPlan(good, write(t, "not a plan")); !errors.Is(err, errImportPlan) {
		t.Errorf("with something else: %v", err)
	}
}
