package afteraction

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// afterBuildInfoSave is the action a committed build publish triggers
// (HOOK-07).
const afterBuildInfoSave = "AFTER_BUILD_INFO_SAVE"

// savedBuild decodes a build.uploaded event, which only a publish stages:
// Append, rename, promotion, deletion and retention stage none, so they run
// no AFTER_BUILD_INFO_SAVE [I]. Its subject has no repository or path, as
// the action takes no filter.
func savedBuild(payload []byte) (subject, bool, error) {
	var e artapi.BuildEvent
	if err := json.Unmarshal(payload, &e); err != nil {
		return subject{}, false, fmt.Errorf("decode build event: %w", err)
	}
	if e.Build.Name == "" {
		return subject{}, false, nil
	}
	return subject{actor: e.Actor}, true, nil
}

// afterBuildRequest builds AFTER_BUILD_INFO_SAVE's input
// (artapi.BuildInfoPayload) from a queued build.uploaded item: the run's
// document as it is stored when the worker runs, read by the identity the
// event recorded rather than carried in the outbox, which also feeds
// webhooks (baseline rule 13). A run deleted, or renamed, before the worker
// runs sends no build, and the run is recorded as any other [I]. A failure
// to read it is retried.
func afterBuildRequest(ctx context.Context, s *Service, it Item) (json.RawMessage, error) {
	var e artapi.BuildEvent
	if err := json.Unmarshal(it.Event, &e); err != nil {
		return nil, fmt.Errorf("decode queued build event: %w", err)
	}
	var req artapi.BuildInfoPayload
	if s.Builds != nil {
		b := e.Build
		doc, buildRepo, err := s.Builds.Document(ctx, b.ProjectKey, b.Name, b.Number, b.Started)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
		case err != nil:
			return nil, fmt.Errorf("%w: read build %s/%s: %w", errTransient, b.Name, b.Number, err)
		default:
			run, err := artapi.NewDetailedBuildRun(doc, buildRepo)
			if err != nil {
				return nil, fmt.Errorf("build %s/%s: %w", b.Name, b.Number, err)
			}
			req.Build = &run
		}
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("encode %s request: %w", afterBuildInfoSave, err)
	}
	return raw, nil
}
