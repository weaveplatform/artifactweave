package federated

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitMFAStatusOf: an administrator's read of a named user's status. It
// answers where the user's own methods refuse (a disabled user, a user of an
// SSO realm) and takes no guard, so a guard that refuses does not stop it.
func TestUnitMFAStatusOf(t *testing.T) {
	ctx := t.Context()
	w := newMFAWorld(t)
	w.enrol(t, "alice")
	guarded := *w.m
	guarded.Guard = func(context.Context) error { return errRead }
	for name, want := range map[string]model.MFAStatus{
		"alice": model.MFAVerify, "lena": model.MFAEnroll, "legacy": model.MFAEnroll,
		// The name is folded before it is read.
		"ALICE": model.MFAVerify,
		// MFA.user refuses these two; the status read answers them.
		"dora": model.MFAEnroll, "sam": model.MFANone, "hugo": model.MFANone,
	} {
		for policy, m := range map[string]*MFA{"guard holds": w.m, "guard refuses": &guarded} {
			if got, err := m.StatusOf(ctx, name); err != nil || got != want {
				t.Errorf("%s, %s: StatusOf = %q, %v; want %s", name, policy, got, err, want)
			}
		}
	}

	_, err := w.m.StatusOf(ctx, "nobody")
	if !errors.Is(err, kernel.ErrNotFound) || !strings.HasPrefix(err.Error(), "mfa status of nobody: ") {
		t.Errorf("StatusOf of an unknown user = %v", err)
	}

	off := *w.m
	off.Enabled = false
	if got, err := off.StatusOf(ctx, "alice"); err != nil || got != model.MFANone {
		t.Errorf("StatusOf with MFA off = %q, %v", got, err)
	}

	// An enrolment that cannot be read is an error, never a status.
	broken := *w.m
	broken.Store = brokenMFAStore{w.db}
	if got, err := broken.StatusOf(ctx, "alice"); !errors.Is(err, errRead) || got != "" {
		t.Errorf("StatusOf over a broken store = %q, %v", got, err)
	}
}
