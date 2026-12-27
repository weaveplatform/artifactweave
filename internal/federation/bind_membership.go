package federation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// Membership returns the federated repository membership service over the
// module's store (decision 0022). kernel.ErrStore when the store has no peer
// records, membership table or work queue.
func (m *Module) Membership() (federated.Membership, error) {
	return m.deps.membership()
}

func (d Deps) membership() (federated.Membership, error) {
	st, ok := d.Store.(federated.Store)
	if !ok {
		return federated.Membership{}, fmt.Errorf("federated repository membership store unavailable: %w", kernel.ErrStore)
	}
	ms := federated.Membership{Store: st, BaseURL: d.BaseURL}
	if e := d.streams.get(); e != nil {
		ms.Changed = func(ctx context.Context, key string) error {
			return e.Wake(ctx, model.RepositoryStream(key)) //nolint:wrapcheck // the engine names the stream
		}
		ms.Dropped = func(ctx context.Context, key, peer string) error {
			return e.Forget(ctx, peer, model.RepositoryStream(key)) //nolint:wrapcheck // the engine names the stream
		}
		ms.Ended = func(ctx context.Context, key string) error {
			return e.Abandon(ctx, model.RepositoryStream(key)) //nolint:wrapcheck // the engine names the stream
		}
	}
	return ms, nil
}

// Operations returns the federation API's configSync, migrate,
// convertToLocal, member URL rewrite, full sync, recovery, member removal,
// prioritization and propagateCreatedTime, for administrators only.
func (m *Module) Operations() (federated.Operations, error) {
	ms, err := m.deps.membership()
	if err != nil {
		return federated.Operations{}, err
	}
	return federated.Operations{
		Membership: ms, Repositories: m.deps.Repositories, Authorize: m.deps.pairingAdministrator,
		Streams: m.Streams, EdgeRole: m.deps.Distribution.EdgeRole,
	}, nil
}

// Receiver returns the peer API's configuration receiver (PUT
// /repositories/{repoKey}).
func (m *Module) Receiver() (federated.Receiver, error) {
	ms, err := m.deps.membership()
	if err != nil {
		return federated.Receiver{}, err
	}
	m.pushMu.Lock()
	log := m.configLog
	m.pushMu.Unlock()
	return federated.Receiver{Membership: ms, Repositories: m.deps.Repositories, EdgeRole: m.deps.Distribution.EdgeRole, Log: log}, nil
}

// OpenConfigSync gives the module the transport configSync sends members
// their configuration through, the signed peer client; RegisterWork then
// registers the send. Without it no configSync work runs, and queued items
// wait for a runtime that has one.
func (m *Module) OpenConfigSync(remote federated.Remote, log *slog.Logger) {
	m.pushMu.Lock()
	defer m.pushMu.Unlock()
	m.configRemote, m.configLog = remote, log
}

// registerConfigSyncWork registers ConfigSyncKind once OpenConfigSync has
// given the module its transport.
func (m *Module) registerConfigSyncWork(queue *work.Queue) error {
	m.pushMu.Lock()
	remote, log := m.configRemote, m.configLog
	m.pushMu.Unlock()
	if remote == nil {
		return nil
	}
	ms, err := m.deps.membership()
	if err != nil {
		return err
	}
	sender := federated.Sender{Membership: ms, Repositories: m.deps.Repositories, Remote: remote, Log: log}
	if err := queue.Handle(federated.ConfigSyncKind, sender.Send); err != nil {
		return fmt.Errorf("register federated configSync: %w", err)
	}
	resyncer := federated.Resyncer{Membership: ms, Remote: remote, Log: log, Repositories: m.deps.Repositories}
	if err := queue.Handle(federated.FullSyncRequestKind, resyncer.Send); err != nil {
		return fmt.Errorf("register federated full-sync requests: %w", err)
	}
	return nil
}

// lifecycleRules is what core/federated decides at a repository's lifetime
// boundaries: artifacts/api's RepositoryLifecycle and RepositoryAdmission.
type lifecycleRules interface {
	artifactsapi.RepositoryLifecycle
	artifactsapi.RepositoryAdmission
}

// repositoryLifecycle answers the repositories API for core/federated's
// lifecycle: every refusal the rules return leaves through answer.
type repositoryLifecycle struct{ rules lifecycleRules }

func (l repositoryLifecycle) ResetRepository(ctx context.Context, key string) error {
	return answer(l.rules.ResetRepository(ctx, key))
}

func (l repositoryLifecycle) RefreshRepository(ctx context.Context, key string) error {
	return answer(l.rules.RefreshRepository(ctx, key))
}

func (l repositoryLifecycle) AdmitRepository(ctx context.Context, c *repo.Config) error {
	return answer(l.rules.AdmitRepository(ctx, c))
}

func (l repositoryLifecycle) CreatedRepository(ctx context.Context, key string) error {
	return answer(l.rules.CreatedRepository(ctx, key))
}

// answer turns a membership refusal into the repositories API's 400.
func answer(err error) error {
	var refusal *federated.RefusalError
	if errors.As(err, &refusal) {
		return apierror.New(http.StatusBadRequest, refusal.Message)
	}
	return err
}

// MembershipLifecycle is the membership part of the module's repository
// lifecycle over st alone, for config apply and the bootstrap descriptor,
// which run without the modules: their federated repositories get the
// member checks and the membership table the repositories API gives, with
// configSync queued for the runtime to send. get reads a stored
// repository in the caller's transaction.
func MembershipLifecycle(
	st federated.Store,
	baseURL string,
	get func(context.Context, string) (repo.Config, error),
) artifactsapi.RepositoryLifecycle {
	return repositoryLifecycle{rules: federated.MembershipLifecycle{
		Membership: federated.Membership{Store: st, BaseURL: baseURL}, Get: get,
	}}
}
