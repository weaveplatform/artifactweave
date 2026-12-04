package model_test

import (
	"errors"
	"math"
	"strings"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

func TestUnitRestoreTotalsRejectsInvalidExpansion(t *testing.T) {
	for _, tc := range []struct {
		name  string
		units []artapi.ArchiveRestoreUnit
	}{
		{name: "empty plan"},
		{name: "empty unit", units: []artapi.ArchiveRestoreUnit{{}}},
		{name: "duplicate across units", units: []artapi.ArchiveRestoreUnit{
			{Files: []artapi.ArchiveRestoreFile{{ID: 1, Size: 20}}},
			{Files: []artapi.ArchiveRestoreFile{{ID: 1, Size: 20}}},
		}},
		{name: "negative size", units: []artapi.ArchiveRestoreUnit{{Files: []artapi.ArchiveRestoreFile{{ID: 1, Size: -1}}}}},
		{name: "byte overflow", units: []artapi.ArchiveRestoreUnit{{Files: []artapi.ArchiveRestoreFile{
			{ID: 1, Size: math.MaxInt64}, {ID: 2, Size: 1},
		}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			count, bytes, err := model.RestoreTotals(tc.units)
			if !errors.Is(err, model.ErrInvalidRestore) || count != 0 || bytes != 0 {
				t.Fatalf("restore totals = %d files, %d bytes, %v", count, bytes, err)
			}
		})
	}
}

func TestUnitArchiveRestoreJobValidatesPersistedReferences(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*model.ArchiveRestoreJob)
		want   error
	}{
		{"settled plan", func(plan *model.ArchiveRestoreJob) { plan.NextUnit = len(plan.Units) }, nil},
		{"invalid execution", func(plan *model.ArchiveRestoreJob) { plan.ExecutionID = 0 }, kernel.ErrInvalid},
		{"cursor beyond plan", func(plan *model.ArchiveRestoreJob) { plan.NextUnit = len(plan.Units) + 1 }, kernel.ErrInvalid},
		{"credential missing", func(plan *model.ArchiveRestoreJob) { plan.Credential = kernel.CredentialReference{} }, kernel.ErrBadCredentials},
		{"empty plan", func(plan *model.ArchiveRestoreJob) { plan.Units = nil }, model.ErrInvalidRestore},
		{"no destination", func(plan *model.ArchiveRestoreJob) { plan.Units[0].Destinations = nil }, kernel.ErrInvalid},
		{"archive ID missing", func(plan *model.ArchiveRestoreJob) { plan.Units[0].Files[0].ID = 0 }, kernel.ErrInvalid},
		{"invalid digest", func(plan *model.ArchiveRestoreJob) { plan.Units[0].Files[0].SHA = "invalid" }, kernel.ErrInvalid},
		{"destination lifetime missing", func(plan *model.ArchiveRestoreJob) { plan.Units[0].Destinations[0].Incarnation = "" }, kernel.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := model.ArchiveRestoreJob{
				ExecutionID: 13, Credential: kernel.CredentialReference{Name: "admin", Password: true},
				Units: []artapi.ArchiveRestoreUnit{{
					Files:        []artapi.ArchiveRestoreFile{{ID: 45, SHA: strings.Repeat("a", 64), Size: 21}},
					Destinations: []artapi.ArchiveRestoreDestination{{Repository: "libs", Incarnation: "initial"}},
				}},
			}
			tc.mutate(&plan)
			if err := plan.Validate(); !errors.Is(err, tc.want) {
				t.Fatalf("validate restore plan = %v, want %v", err, tc.want)
			}
		})
	}
}
