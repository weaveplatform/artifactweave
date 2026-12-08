package restore

import (
	"context"
	"encoding/json"
	"fmt"
	"path"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

func (s Service) recordUnit(
	ctx context.Context, id int64, next int, unit artapi.ArchiveRestoreUnit,
	target *artapi.ArchiveRestoreDestination, fence leaseFence, reason string,
) error {
	if err := s.Store.ArchiveRestore().Advance(ctx, id, next); err != nil {
		return fmt.Errorf("advance archive restore progress: %w", err)
	}
	if target == nil {
		// The reason commits with the failed count, so the history never
		// shows a failure without one.
		failure := model.ArchiveRestoreFailure{Unit: next, Reason: reason}
		if err := s.Store.ArchiveRestore().Fail(ctx, id, failure); err != nil {
			return fmt.Errorf("record archive restore failure reason: %w", err)
		}
	}
	execution, err := s.execution(ctx, id)
	if err != nil {
		return err
	}
	count, bytes := int64(len(unit.Files)), int64(0)
	for _, file := range unit.Files {
		bytes += file.Size
	}
	if target == nil {
		execution.Failed += count
		execution.FailureBytes += bytes
		execution.State = model.ExecutionInProgressWithErrors
	} else {
		execution.Completed += count
		execution.SuccessBytes += bytes
		if execution.Failed == 0 {
			execution.State = model.ExecutionInProgress
		}
		if err := recordDestination(&execution, *target); err != nil {
			return err
		}
	}
	if execution.Completed+execution.Failed > execution.Total || execution.SuccessBytes+execution.FailureBytes > execution.TotalBytes {
		return fmt.Errorf("archive restore progress exceeds the selected bounds: %w", kernel.ErrStore)
	}
	if err := s.Store.Archive().UpdateExecution(ctx, execution); err != nil {
		return fmt.Errorf("write archive restore progress: %w", err)
	}
	return s.publication(ctx, fence)
}

func recordDestination(execution *model.ArchiveExecution, destination artapi.ArchiveRestoreDestination) error {
	var status Destination
	if err := json.Unmarshal(execution.Destination, &status); err != nil {
		return fmt.Errorf("read archive restore destination: %w", err)
	}
	if destination.Rule != "" {
		if status.Path == "" && !status.Mixed {
			status.Configuration = destination.Rule
		} else if status.Configuration != destination.Rule {
			status.Configuration = ""
		}
	}
	if !status.Mixed {
		actual := path.Join(destination.Repository, destination.Prefix)
		switch {
		case status.Path == "":
			status.Path = actual
		case status.Path != actual:
			status.Path, status.Mixed = "", true
		}
	}
	var err error
	execution.Destination, err = json.Marshal(status)
	if err != nil {
		return fmt.Errorf("update archive restore destination: %w", err)
	}
	return nil
}
