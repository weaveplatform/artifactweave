package crowd

import (
	"context"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/federated"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
)

// Ref is the one Crowd provider: the settings are a singleton, so its name
// is the document's key [I].
var Ref = accessapi.ExternalProvider{Kind: accessapi.ExternalCrowd, Name: key}

// Provider is the Crowd settings as federated.Provider: what publication
// takes from them, read now on every call.
type Provider struct {
	Service Service
}

var _ federated.Provider = Provider{}

// Ref implements federated.Provider.
func (Provider) Ref() accessapi.ExternalProvider { return Ref }

// Settings implements federated.Provider. It reads the stored document in
// the transaction ctx carries, or in its own short read, never through
// Snapshot's guard: publication calls it inside a transaction that already
// holds the guard.
//
// Crowd's groups always sync (SyncGroups), and override_all_groups_upon_login
// is the one explicit replace control (decision 19): off, a sign-in only adds
// the Crowd groups that exist locally; on, it also leaves the groups Crowd
// added that it no longer names. Memberships Crowd did not add are never
// touched either way (federated.Logins.PublishGroups).
func (p Provider) Settings(ctx context.Context) (federated.Settings, error) {
	s := p.Service
	s.Tx, s.Guard = nil, nil
	snap, err := s.Snapshot(ctx)
	if err != nil {
		return federated.Settings{}, err
	}
	c := snap.Settings
	return federated.Settings{
		Enabled: c.EnableIntegration, Revision: snap.Revision, AutoCreate: c.AutoUserCreation,
		ProfileUpdatable: c.AllowUserToAccessProfile, SyncGroups: true,
		ReplaceGroups: c.OverrideAllGroupsUponLogin, Realm: model.RealmCrowd,
	}, nil
}

// Source is the federated.Source of the Crowd provider over s: the one
// provider while a document is stored, enabled or not, and none before the
// first write. It reads per call and caches nothing, so a settings write is
// seen by the next call.
func Source(s Service) federated.Source {
	s.Tx, s.Guard = nil, nil
	return func(ctx context.Context) ([]federated.Provider, error) {
		_, found, err := s.load(ctx)
		if err != nil || !found {
			return nil, err
		}
		return []federated.Provider{Provider{Service: s}}, nil
	}
}
