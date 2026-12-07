package model_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
)

var (
	t0  = time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	yes = true
)

func TestUnitWorkers(t *testing.T) {
	if !model.WorkerAction("BEFORE_DOWNLOAD").Before() || !model.WorkerAction("ALT_REMOTE_PATH").Before() ||
		model.WorkerAction("AFTER_CREATE").Before() || model.WorkerAction("GENERIC_EVENT").Before() {
		t.Error("WorkerAction.Before")
	}
	wf := model.WorkerFilter{
		RepoKeys:        []string{"libs"},
		AnyRemote:       &yes,
		ExcludePatterns: []string{"*.tmp"},
	}
	cases := []struct {
		key  string
		c    repo.Class
		path string
		want bool
	}{
		{"libs", repo.Local, "a.jar", true},
		{"libs", repo.Local, "a.tmp", false},
		{"cache", repo.Remote, "a.jar", true},
		{"other", repo.Local, "a.jar", false},
		{"fed", repo.Federated, "a.jar", false},
	}
	for _, c := range cases {
		if got := wf.Matches(c.key, c.c, c.path); got != c.want {
			t.Errorf("%+v = %v", c, got)
		}
	}
	if !(model.WorkerFilter{AnyLocal: &yes, AnyFederated: &yes}).Matches(
		"fed",
		repo.Federated,
		"x",
	) {
		t.Error("AnyFederated")
	}
	w := model.Worker{BlockedUntil: t0}
	if !w.Blocked(t0.Add(-time.Second)) || w.Blocked(t0) {
		t.Error("Blocked")
	}
	if err := model.ValidateWorkerState(
		map[string]string{"k": strings.Repeat("é", model.MaxWorkerStateValue)},
	); err != nil {
		t.Errorf("limits count characters, not bytes: %v", err)
	}
	tooMany := map[string]string{}
	for i := range model.MaxWorkerStateItems + 1 {
		tooMany[strings.Repeat("k", i+1)] = "v"
	}
	for _, bad := range []map[string]string{
		tooMany,
		{"": "v"},
		{strings.Repeat("k", model.MaxWorkerStateKey+1): "v"},
		{"k": strings.Repeat("v", model.MaxWorkerStateValue+1)},
	} {
		if err := model.ValidateWorkerState(bad); !errors.Is(err, model.ErrInvalidWorker) {
			t.Errorf("%d items: %v", len(bad), err)
		}
	}
}

func TestUnitValidateWorkerSourceCountsCharacters(t *testing.T) {
	// "é" is two bytes in UTF-8, so a byte count would refuse the first source.
	ok := []string{
		strings.Repeat("é", model.MaxWorkerSource),
		"export default async () => ({status: 1})",
	}
	for _, src := range ok {
		if err := model.ValidateWorkerSource(src, model.MaxWorkerSource); err != nil {
			t.Errorf("%d characters: %v", len([]rune(src)), err)
		}
	}
	for _, src := range []string{"", strings.Repeat("é", model.MaxWorkerSource+1)} {
		err := model.ValidateWorkerSource(src, model.MaxWorkerSource)
		var list model.CompileErrors
		if !errors.Is(err, model.ErrInvalidWorker) || !errors.Is(err, model.ErrCompile) ||
			!errors.As(err, &list) {
			t.Fatalf("%d characters: %v", len([]rune(src)), err)
		}
		if want := "source must be 1 to 100000 characters"; len(list) != 1 ||
			list[0].Message != want {
			t.Errorf("%d characters: %v, want %q", len([]rune(src)), list, want)
		}
	}
	if err := model.ValidateWorkerSource("abc", 2); err == nil ||
		err.Error() != "invalid worker: source must be 1 to 2 characters" {
		t.Errorf("configured limit: %v", err)
	}
}

func TestUnitCompileErrors(t *testing.T) {
	list := model.CompileErrors{
		{Line: 2, Column: 5, Message: `Unexpected ";"`},
		{Message: "worker code must export a default function"},
	}
	want := `2:5: Unexpected ";"; worker code must export a default function`
	if got := list.Error(); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if !errors.Is(list, model.ErrCompile) || errors.Is(list, model.ErrInvalidWorker) {
		t.Error("CompileErrors matches ErrCompile only")
	}
}
