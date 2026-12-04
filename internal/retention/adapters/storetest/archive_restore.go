package storetest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

var errRestoreUnitAbort = errors.New("failed unit must keep cursor")

func archiveRestoreContract(t *testing.T, st port.Store) {
	t.Helper()
	ctx := t.Context()
	s := st.(interface {
		ArchiveRestore() port.ArchiveRestoreStore
	}).ArchiveRestore()
	run := storekit.Get[model.ArchiveExecution](t)(st.Archive().CreateExecution(ctx, model.ArchiveExecution{
		Kind: model.ExecutionRestore, State: model.ExecutionPending, Started: storekit.At(7),
	}))
	plan := model.ArchiveRestoreJob{
		ExecutionID: run.ID, Credential: kernel.CredentialReference{Name: "admin", TokenID: "original-token"},
		Units: []artapi.ArchiveRestoreUnit{{
			Files:        []artapi.ArchiveRestoreFile{{ID: 32, SHA: strings.Repeat("f", 64), Size: 17}},
			Destinations: []artapi.ArchiveRestoreDestination{{Repository: "libs", Incarnation: "initial"}},
		}},
	}
	storekit.WantErr(t, s.Create(ctx, plan), kernel.ErrInvalid)
	storekit.Must(t, st.Tx(ctx, func(ctx context.Context) error { return s.Create(ctx, plan) }))
	storekit.Same(t, "restore plan round-trip", plan, storekit.Get[model.ArchiveRestoreJob](t)(s.Job(ctx, run.ID)))
	storekit.WantErr(t, s.Advance(ctx, run.ID, 0), kernel.ErrInvalid)
	err := st.Tx(ctx, func(ctx context.Context) error {
		if err := s.Advance(ctx, run.ID, 0); err != nil {
			return fmt.Errorf("advance archive restore test unit: %w", err)
		}
		return errRestoreUnitAbort
	})
	storekit.WantErr(t, err, errRestoreUnitAbort)
	storekit.Same(t, "rollback preserves cursor", plan, storekit.Get[model.ArchiveRestoreJob](t)(s.Job(ctx, run.ID)))
	storekit.Must(t, st.Tx(ctx, func(ctx context.Context) error { return s.Advance(ctx, run.ID, 0) }))
	plan.NextUnit = 1
	storekit.Same(t, "committed cursor advances", plan, storekit.Get[model.ArchiveRestoreJob](t)(s.Job(ctx, run.ID)))
	storekit.WantErr(t, st.Tx(ctx, func(ctx context.Context) error { return s.Advance(ctx, run.ID, 0) }), kernel.ErrConflict)
	storekit.WantErr(t, st.Tx(ctx, func(ctx context.Context) error { return s.Advance(ctx, run.ID, 1) }), kernel.ErrConflict)
}
