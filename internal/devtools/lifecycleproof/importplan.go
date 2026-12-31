package lifecycleproof

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
)

var errImportPlan = errors.New("the plan on the imported state differs from what the provider cannot import")

const projectAddress = "project.lifecycle"

// imported are the resources of the reference, each of which run.sh imports.
var imported = []string{
	"platform_lifecycle.project",
	"platform_lifecycle_stage.global",
	"platform_lifecycle_stage.project",
	"platform_lifecycle_stage.spare",
	projectAddress,
}

// planned is the part of terraform show -json that the proof reads.
type planned struct {
	ResourceChanges []resourceChange `json:"resource_changes"`
}

type resourceChange struct {
	Address string `json:"address"`
	Change  struct {
		Actions      []string       `json:"actions"`
		Before       map[string]any `json:"before"`
		After        map[string]any `json:"after"`
		AfterUnknown map[string]any `json:"after_unknown"`
	} `json:"change"`
}

// ImportPlan checks the plan, as terraform show -json prints it, that follows
// the import of the whole reference. Every resource must be unchanged except
// project.lifecycle, whose import by jfrog/project 1.9.9 cannot give an empty
// plan whatever the server answers: it leaves the provider's four
// use_project_*_resource switches unset, which are true by default, and while
// they are unset it reads the project's repositories into repos. The one the
// project has is the build-info repository the server creates with it. Those
// differences must all be there and no other may be, so a server that reads
// back anything else wrongly still fails, as does a provider that changes.
func ImportPlan(fixturePath, planPath string) error {
	f, err := readFixture(fixturePath)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(planPath)
	if err != nil {
		return fmt.Errorf("read the plan: %w", err)
	}
	var plan planned
	if err := json.Unmarshal(data, &plan); err != nil {
		return fmt.Errorf("%w: decode it: %w", errImportPlan, err)
	}
	addresses := make([]string, 0, len(plan.ResourceChanges))
	for _, r := range plan.ResourceChanges {
		addresses = append(addresses, r.Address)
	}
	slices.Sort(addresses)
	if !slices.Equal(addresses, imported) {
		return fmt.Errorf("%w: it covers %q, want %q", errImportPlan, addresses, imported)
	}
	for _, r := range plan.ResourceChanges {
		if r.Address == projectAddress {
			err = projectImport(r, f.ProjectKey)
		} else if !slices.Equal(r.Change.Actions, []string{"no-op"}) {
			err = fmt.Errorf("%w: %s has the actions %q, want none", errImportPlan, r.Address, r.Change.Actions)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// projectImport compares the attributes that differ, by name and value.
func projectImport(r resourceChange, key string) error {
	if !slices.Equal(r.Change.Actions, []string{"update"}) {
		return fmt.Errorf("%w: %s has the actions %q, want an update in place", errImportPlan, r.Address, r.Change.Actions)
	}
	type values struct{ before, after any }
	want := map[string]values{
		"repos":                           {[]any{key + "-build-info"}, nil},
		"use_project_group_resource":      {nil, true},
		"use_project_repository_resource": {nil, true},
		"use_project_role_resource":       {nil, true},
		"use_project_user_resource":       {nil, true},
	}
	got := map[string]values{}
	for _, attributes := range []map[string]any{r.Change.Before, r.Change.After} {
		for name := range attributes {
			v := values{r.Change.Before[name], r.Change.After[name]}
			if !reflect.DeepEqual(v.before, v.after) {
				got[name] = v
			}
		}
	}
	// The provider computes id again in every update, so a plan cannot know
	// it. The key it must come back as is what the resource already has.
	if got["id"] == (values{key, nil}) && r.Change.AfterUnknown["id"] == true {
		delete(got, "id")
		delete(r.Change.AfterUnknown, "id")
	}
	for name, v := range r.Change.AfterUnknown {
		if unknown(v) {
			return fmt.Errorf("%w: %s would only learn %s in the apply", errImportPlan, r.Address, name)
		}
	}
	if !reflect.DeepEqual(got, want) {
		names := func(m map[string]values) string { return strings.Join(slices.Sorted(maps.Keys(m)), ", ") }
		return fmt.Errorf("%w: %s changes %s, want exactly %s with their known values",
			errImportPlan, r.Address, names(got), names(want))
	}
	return nil
}

// unknown reports whether v, a value of after_unknown, marks anything: a
// nested block with nothing unknown is there as an empty object.
func unknown(v any) bool {
	switch v := v.(type) {
	case bool:
		return v
	case []any:
		return slices.ContainsFunc(v, unknown)
	case map[string]any:
		return slices.ContainsFunc(slices.Collect(maps.Values(v)), unknown)
	default:
		return false
	}
}
