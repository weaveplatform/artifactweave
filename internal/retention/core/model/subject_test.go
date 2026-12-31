package model_test

import (
	"errors"
	"testing"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

func subjectEntry(state model.CleanupEntryState) model.CleanupEntry {
	return model.CleanupEntry{
		RunID: 1, EntityID: 2, VersionID: 2, Revision: 1, Kind: model.CleanupSubjectEntry, State: state, Reason: "selected",
		Subject: &model.CleanupSubject{
			ItemType: model.CleanupReleaseBundle, Repository: "release-bundles-v2", Name: "app", Version: "1.0",
			Created: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Revision: "r1", Files: 2, Bytes: 10,
		},
	}
}

func TestUnitCleanupSubjectEntryValidate(t *testing.T) {
	for _, state := range []model.CleanupEntryState{model.CleanupPending, model.CleanupSelected, model.CleanupDeleted, model.CleanupSkipped, model.CleanupEntryFailed} {
		if err := subjectEntry(state).Validate(); err != nil {
			t.Fatalf("a %s subject entry is invalid: %v", state, err)
		}
	}
	build := subjectEntry(model.CleanupPending)
	build.Subject.ItemType = model.CleanupBuild
	if err := build.Validate(); err != nil {
		t.Fatal("a build subject entry is invalid", err)
	}
	for name, mutate := range map[string]func(*model.CleanupEntry){
		"no subject":         func(e *model.CleanupEntry) { e.Subject = nil },
		"two positions":      func(e *model.CleanupEntry) { e.VersionID = 3 },
		"item effect":        func(e *model.CleanupEntry) { e.Removed = &artifactsapi.RemovedItem{ID: 2, Size: 10} },
		"indexed snapshot":   func(e *model.CleanupEntry) { e.Snapshot.ID = 2 },
		"snapshot path":      func(e *model.CleanupEntry) { e.Snapshot.Path = "a/b" },
		"package subject":    func(e *model.CleanupEntry) { e.Subject.ItemType = model.CleanupPackage },
		"no repository":      func(e *model.CleanupEntry) { e.Subject.Repository = "" },
		"no name":            func(e *model.CleanupEntry) { e.Subject.Name = "" },
		"no version":         func(e *model.CleanupEntry) { e.Subject.Version = "" },
		"negative files":     func(e *model.CleanupEntry) { e.Subject.Files = -1 },
		"negative bytes":     func(e *model.CleanupEntry) { e.Subject.Bytes = -1 },
		"unknown state":      func(e *model.CleanupEntry) { e.State = "removed" },
		"no identity":        func(e *model.CleanupEntry) { e.RunID = 0 },
		"item with subject":  func(e *model.CleanupEntry) { e.Kind = model.CleanupItemEntry },
		"version w/ subject": func(e *model.CleanupEntry) { e.Kind = model.CleanupVersionEntry },
	} {
		e := subjectEntry(model.CleanupPending)
		mutate(&e)
		if err := e.Validate(); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("%s: Validate = %v", name, err)
		}
	}
}

func TestUnitCleanupSubjectEntryAdvance(t *testing.T) {
	advance := func(old model.CleanupEntry, mutate func(*model.CleanupEntry)) error {
		next := old
		subject := *old.Subject
		next.Subject = &subject
		next.Revision++
		mutate(&next)
		return model.ValidateCleanupEntryAdvance(old, next)
	}
	pending := subjectEntry(model.CleanupPending)
	// Remove sets Kept; a stored copy comes back in another location.
	if err := advance(pending, func(e *model.CleanupEntry) {
		e.State, e.Reason, e.Subject.Kept = model.CleanupDeleted, "removed_with_kept_paths", []string{"libs/a.jar"}
		e.Subject.Created = e.Subject.Created.In(time.FixedZone("east", 3600))
	}); err != nil {
		t.Fatal("an acknowledged removal was refused", err)
	}
	for _, state := range []model.CleanupEntryState{model.CleanupSkipped, model.CleanupEntryFailed} {
		if err := advance(pending, func(e *model.CleanupEntry) { e.State = state }); err != nil {
			t.Fatal("a pending subject could not settle", state, err)
		}
	}
	if err := advance(subjectEntry(model.CleanupSelected), func(e *model.CleanupEntry) { e.State = model.CleanupSkipped }); err != nil {
		t.Fatal("a dry-run selection could not become skipped", err)
	}
	for name, tc := range map[string]struct {
		old    model.CleanupEntry
		mutate func(*model.CleanupEntry)
	}{
		"changed revision": {pending, func(e *model.CleanupEntry) { e.Subject.Revision = "r2" }},
		"changed bytes":    {pending, func(e *model.CleanupEntry) { e.Subject.Bytes = 11 }},
		"changed created":  {pending, func(e *model.CleanupEntry) { e.Subject.Created = e.Subject.Created.Add(time.Second) }},
		"changed stages":   {pending, func(e *model.CleanupEntry) { e.Subject.Stages = []string{"PROD"} }},
		"stale revision":   {pending, func(e *model.CleanupEntry) { e.Revision++ }},
		"after deletion":   {subjectEntry(model.CleanupDeleted), func(e *model.CleanupEntry) { e.State = model.CleanupSkipped }},
		"after refusal":    {subjectEntry(model.CleanupSkipped), func(e *model.CleanupEntry) { e.State = model.CleanupDeleted }},
		"after failure":    {subjectEntry(model.CleanupEntryFailed), func(e *model.CleanupEntry) { e.State = model.CleanupSkipped }},
		"selected removed": {subjectEntry(model.CleanupSelected), func(e *model.CleanupEntry) { e.State = model.CleanupEntryFailed }},
	} {
		if err := advance(tc.old, tc.mutate); !errors.Is(err, kernel.ErrConflict) {
			t.Errorf("%s: advance = %v", name, err)
		}
	}
	if model.SameCleanupIntent(pending, model.CleanupEntry{RunID: 1, EntityID: 2, VersionID: 2, Kind: model.CleanupSubjectEntry}) {
		t.Error("an entry without a subject matched one with a subject")
	}
}

func TestUnitCleanupSubjectProgress(t *testing.T) {
	removing := model.CleanupProgress{RunID: 1, Revision: 1, Phase: model.CleanupRemoving, Subjects: 3}
	if err := removing.Validate(); err != nil {
		t.Fatal("a subject run cannot remove", err)
	}
	for name, p := range map[string]model.CleanupProgress{
		"removing nothing":     {RunID: 1, Revision: 1, Phase: model.CleanupRemoving},
		"negative subjects":    {RunID: 1, Revision: 1, Phase: model.CleanupRepositories, Subjects: -1},
		"candidates unindexed": {RunID: 1, Revision: 1, Phase: model.CleanupCandidates, Subjects: 3},
		"skipping unindexed":   {RunID: 1, Revision: 1, Phase: model.CleanupSkipping, Subjects: 3},
	} {
		if err := p.Validate(); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("%s: Validate = %v", name, err)
		}
	}
}

func TestUnitCleanupExecutionItemTypes(t *testing.T) {
	for _, itemType := range []model.CleanupItemType{model.CleanupPackage, model.CleanupBuild, model.CleanupReleaseBundle, "archive"} {
		e := model.CleanupExecution{
			RunID: 1, At: time.Unix(1, 0), Credential: kernel.CredentialReference{Name: "admin", Password: true},
			Policy: model.CleanupPolicy{Key: "p", Revision: "r1", ItemType: itemType},
		}
		err := e.Validate()
		if want := itemType != "archive"; (err == nil) != want {
			t.Errorf("%s execution: Validate = %v", itemType, err)
		}
	}
}
