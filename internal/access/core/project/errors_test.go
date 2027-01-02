package project_test

import (
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/project"
)

// TestUnitProjectErrorTexts pins the texts the project and project
// environment operations answer with. Every one stays an ErrInvalid, which is
// what their 400 comes from.
func TestUnitProjectErrorTexts(t *testing.T) {
	for _, c := range []struct {
		err  error
		text string
		used bool
	}{
		{&project.InUseError{Environment: "a-QA", Repository: "r"}, `environment "a-QA" is assigned to a repository: invalid`, true},
		{&project.InUseError{Environment: "a-QA", Role: "ci"}, `environment "a-QA" is assigned to a role: invalid`, true},
		{&project.InLifecycleError{Environment: "a-QA"}, `environment "a-QA" is used in a lifecycle: in use`, true},
		{&project.LimitError{Scope: "project", Limit: 30}, "at most 30 project environments may exist: invalid", false},
		{&project.HoldsRepositoriesError{Repositories: []string{"a"}}, "Project containing resources can't be removed: [repo/a]", false},
		{&project.HoldsRepositoriesError{Repositories: []string{"a", "b"}}, "Project containing resources can't be removed: [repo/a, repo/b]", false},
	} {
		if c.err.Error() != c.text || !errors.Is(c.err, project.ErrInvalid) || errors.Is(c.err, project.ErrInUse) != c.used {
			t.Errorf("%T = %q, want %q", c.err, c.err, c.text)
		}
	}
}
