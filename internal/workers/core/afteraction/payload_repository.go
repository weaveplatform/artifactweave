package afteraction

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// The repository after-actions (HOOK-06).
const (
	afterRepoCreate = "AFTER_REPO_CREATE"
	afterRepoUpdate = "AFTER_REPO_UPDATE"
	afterRepoDelete = "AFTER_REPO_DELETE"
)

// changedRepository decodes a repository.created, .updated or .deleted
// event. Its subject is the repository, with the class the event records,
// so a deleted repository's workers still match their any* switches, and
// no path: a repository action's filter ignores the path patterns [I].
func changedRepository(payload []byte) (subject, bool, error) {
	var e artapi.RepositoryEvent
	if err := json.Unmarshal(payload, &e); err != nil {
		return subject{}, false, fmt.Errorf("decode repository event: %w", err)
	}
	if e.Repository.Key == "" {
		return subject{}, false, nil
	}
	return subject{repoKey: e.Repository.Key, actor: e.Actor, class: e.Class, owner: e.Repository.ProjectKey}, true, nil
}

// afterRepoRequest builds AFTER_REPO_CREATE's, AFTER_REPO_UPDATE's or
// AFTER_REPO_DELETE's input (artapi.RepositoryPayload) from a queued
// repository event, as JFrog's 7.x samples give them:
//   - a create's config is the configuration as it is when the worker
//     runs, an administrator's read without credentials, and absent once
//     the repository is gone [I];
//   - an update's changeAttributes are the ones the event recorded, a
//     credential's masked;
//   - a delete's statusCode is 200 and partial false: the event records
//     only a whole, committed removal [I].
//
// userContext.isToken is false [I]: the event keeps not how the actor
// authenticated.
func afterRepoRequest(ctx context.Context, s *Service, it Item) (json.RawMessage, error) {
	var e artapi.RepositoryEvent
	if err := json.Unmarshal(it.Event, &e); err != nil {
		return nil, fmt.Errorf("decode queued repository event: %w", err)
	}
	user := principal(e.Actor)
	c := repo.Config{
		Key: e.Repository.Key, Class: e.Class, PackageType: e.Repository.PackageType,
		ProjectKey: e.Repository.ProjectKey, Environments: e.Environments,
	}
	req := artapi.RepositoryPayload{
		Context:  artapi.RepoEventContext{Actor: user},
		Metadata: artapi.NewRepoMetadata(c),
		UserContext: artapi.RepoUserContext{
			GateUserContext: artapi.GateUserContext{ID: user, Realm: "internal"},
			TriggerSource:   artapi.RepoTriggerSource,
		},
	}
	switch it.Action {
	case afterRepoCreate:
		stored, err := s.Repositories.Get(ctx, e.Repository.Key)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
		case err != nil:
			return nil, fmt.Errorf("%w: read repository %q: %w", errTransient, e.Repository.Key, err)
		default:
			config := repo.Full(stored)
			req.Config = &config
		}
	case afterRepoUpdate:
		changes := e.Changes
		if changes == nil {
			changes = []artapi.RepoChangeAttribute{}
		}
		req.ChangeAttributes = &changes
	case afterRepoDelete:
		status, partial := http.StatusOK, false
		req.StatusCode, req.Partial = &status, &partial
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("encode %s request: %w", it.Action, err)
	}
	return raw, nil
}
