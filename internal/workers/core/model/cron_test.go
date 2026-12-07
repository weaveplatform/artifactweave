package model_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

// TestUnitWorkerFilterTriState: a switch never sent and one sent false both
// count as false, and AnyRepository needs one true switch.
func TestUnitWorkerFilterTriState(t *testing.T) {
	no := false
	for _, f := range []model.WorkerFilter{{}, {AnyLocal: &no, AnyRemote: &no, AnyFederated: &no}} {
		if f.Matches("libs", repo.Local, "a.jar") || f.AnyRepository() {
			t.Errorf("%+v selects", f)
		}
	}
	if !(model.WorkerFilter{AnyRemote: &yes}).AnyRepository() {
		t.Error("AnyRepository with anyRemote")
	}
}

// TestUnitValidateCron: the five-field expressions the pinned client's parser
// takes are accepted and the rest refused, six fields and descriptors among
// them.
func TestUnitValidateCron(t *testing.T) {
	for _, ok := range []string{
		"* * * * *", "*/5 * * * *", "0 0 1 1 0", "59 23 31 12 6", "0 9-17/2 * * MON-FRI",
		"0 0 ? * sun", "5/15 * * jan,Mar,DEC *", "1,2,3 0 1-31 * *", "  0  0 * * *  ",
	} {
		if err := model.ValidateCron(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"", "* * * *", "0 * * * * *", "@daily", "60 * * * *", "* 24 * * *", "* * 0 * *",
		"* * * 13 *", "* * * * 7", "*/0 * * * *", "5-1 * * * *", "1-2-3 * * * *", "a * * * *",
		"-1 * * * *", "1/2/3 * * * *", "1, * * * *", "* * * FOO *",
	} {
		err := model.ValidateCron(bad)
		if !errors.Is(err, model.ErrInvalidWorker) || !strings.Contains(err.Error(), "invalid cron expression") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestUnitValidateTimezone(t *testing.T) {
	for _, ok := range []string{"UTC", "Europe/Paris", "America/New_York"} {
		if err := model.ValidateTimezone(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "Local", "Mars/Olympus", "../etc"} {
		if err := model.ValidateTimezone(bad); !errors.Is(err, model.ErrInvalidWorker) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}
