package delivery_test

import (
	"context"
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/notifications/core/delivery"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

var errIdentityUnreadable = errors.New("identity unreadable")

type unreadableIdentity struct{ instance.InstanceStore }

func (unreadableIdentity) ID(context.Context) (string, error) {
	return "", errIdentityUnreadable
}

type unreadableInstance struct{}

func (unreadableInstance) Instance() instance.InstanceStore { return unreadableIdentity{} }

// A configured instance id is reported without reading the store; without
// one the store is read, and neither a missing nor an unreadable store
// yields a payload identity with no source.
func TestUnitIdentityOrigin(t *testing.T) {
	got, err := delivery.Identity{
		ServiceURL: "https://aw.example", InstanceID: "jfrt@configured", Instance: unreadableInstance{},
	}.Origin(t.Context())
	if err != nil || got != (delivery.Origin{JPDOrigin: "https://aw.example", InstanceID: "jfrt@configured"}) {
		t.Fatalf("configured id: %+v, %v", got, err)
	}
	if got, err := (delivery.Identity{ServiceURL: "https://aw.example"}).Origin(t.Context()); !errors.Is(err, kernel.ErrStore) || got != (delivery.Origin{}) {
		t.Fatalf("no instance store: %+v, %v", got, err)
	}
	if got, err := (delivery.Identity{Instance: unreadableInstance{}}).Origin(t.Context()); !errors.Is(err, errIdentityUnreadable) || got != (delivery.Origin{}) {
		t.Fatalf("unreadable identity: %+v, %v", got, err)
	}
}
