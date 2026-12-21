package httpsso

import (
	"context"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/federated"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
)

// ProviderName is the one HTTP SSO provider's name: the settings are a
// singleton, stored under Key.
const ProviderName = Key

// Ref names the HTTP SSO provider, as every assertion the adapter publishes
// and every ownership row it writes names it.
var Ref = accessapi.ExternalProvider{Kind: accessapi.ExternalHTTPSSO, Name: ProviderName}

var _ federated.Provider = Provider{}

// Provider is HTTP SSO as access/core/federated counts and publishes it
// (HSSO-02). Every Settings call reads the stored settings again through
// Service.Snapshot, which joins the transaction ctx carries.
type Provider struct {
	Service Service
}

// Ref implements federated.Provider.
func (Provider) Ref() accessapi.ExternalProvider { return Ref }

// Settings implements federated.Provider. The provider is enabled only while
// http_sso_proxied is on and some proxy is trusted: a document left enabled
// with an empty trust list signs nobody in, so it must not keep internal
// passwords off either. Groups come from the LDAP lookup behind
// sync_ldap_groups, which 7.x applies as the user's whole LDAP group set
// (decision 19, LDAP-03's rule), so the provider replaces its ldap-realm
// groups rather than only adding.
func (p Provider) Settings(ctx context.Context) (federated.Settings, error) {
	snap, err := p.Service.Snapshot(ctx)
	if err != nil {
		return federated.Settings{}, err
	}
	return settingsOf(snap, p.Service.trusted()), nil
}

func settingsOf(snap Snapshot, trusted int) federated.Settings {
	return federated.Settings{
		Enabled: snap.Enabled && trusted > 0, Revision: snap.Revision,
		AutoCreate: snap.AutoCreate, ProfileUpdatable: snap.ProfileUpdatable,
		SyncGroups: snap.SyncGroups, ReplaceGroups: true, GroupRealm: model.RealmLDAP,
		Realm: model.RealmHTTPSSO,
	}
}

// Source is the federated.Source of HTTP SSO over svc: the one provider once
// settings are stored, and none before, read again on every call.
func Source(svc Service) federated.Source {
	return func(ctx context.Context) ([]federated.Provider, error) {
		snap, err := svc.Snapshot(ctx)
		if err != nil {
			return nil, err
		}
		if !snap.Stored {
			return nil, nil
		}
		return []federated.Provider{Provider{Service: svc}}, nil
	}
}
