package roles_test

import (
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/roles"
)

// TestUnitEnvironmentErrorTexts pins the texts the environment operations
// answer with, which these errors only carry in parts.
func TestUnitEnvironmentErrorTexts(t *testing.T) {
	for _, c := range []struct {
		err    error
		text   string
		target error
	}{
		{&roles.InUseError{Environment: "QA", Repository: "r"}, `environment "QA" is assigned to repository r: in use`, roles.ErrInUse},
		{&roles.InUseError{Environment: "QA", Role: "ci"}, `environment "QA" is assigned to role ci: in use`, roles.ErrInUse},
		{&roles.InLifecycleError{Environment: "QA"}, `environment "QA" is used in a lifecycle: in use`, roles.ErrInUse},
		{&roles.LimitError{Scope: "global", Limit: 10}, "at most 10 global environments may exist: invalid", roles.ErrInvalid},
	} {
		if c.err.Error() != c.text || !errors.Is(c.err, c.target) {
			t.Errorf("%T = %q, want %q wrapping %v", c.err, c.err, c.text, c.target)
		}
	}
}
