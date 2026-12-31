package project_test

import (
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/project"
)

// TestUnitProjectEnvironmentErrorTexts pins the texts the project
// environment operations answer with. Every one stays an ErrInvalid, which is
// what their 400 comes from.
func TestUnitProjectEnvironmentErrorTexts(t *testing.T) {
	for _, c := range []struct {
		err  error
		text string
		used bool
	}{
		{&project.InUseError{Environment: "a-QA", Repository: "r"}, `environment "a-QA" is assigned to a repository: invalid`, true},
		{&project.InUseError{Environment: "a-QA", Role: "ci"}, `environment "a-QA" is assigned to a role: invalid`, true},
		{&project.InLifecycleError{Environment: "a-QA"}, `environment "a-QA" is used in a lifecycle: in use`, true},
		{&project.LimitError{Scope: "project", Limit: 10}, "at most 10 project environments may exist: invalid", false},
	} {
		if c.err.Error() != c.text || !errors.Is(c.err, project.ErrInvalid) || errors.Is(c.err, project.ErrInUse) != c.used {
			t.Errorf("%T = %q, want %q", c.err, c.err, c.text)
		}
	}
}
