package federation_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/federation"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/topology"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitPlatformFederationsBound: the module serves platform federations
// over its own store, administrators only, naming its followers; a store
// without peer records serves none.
func TestUnitPlatformFederationsBound(t *testing.T) {
	store := inmem.New()
	if err := store.Peers().Put(t.Context(), model.Peer{
		InstanceID: "jfrt@00000000-0000-4000-8000-000000000002", BaseURL: "https://b.example",
		FollowerID: "berlin", UseCases: []model.UseCase{model.UsePlatformFederation},
	}); err != nil {
		t.Fatal(err)
	}
	access := pushAccess()
	access.Authorizer = &accessapitest.Authorizer{DecideFunc: func(_ context.Context, s accessapi.Subject, _ bool) (accessapi.Decider, error) {
		return &accessapitest.Decider{Admin: s.Name == "admin"}, nil
	}}
	m, err := federation.New(federation.Deps{Store: store, Access: access})
	if err != nil {
		t.Fatal(err)
	}
	in := topology.NewFederation{
		Name:     "curation",
		Groups:   map[string][]string{topology.SourceGroup: {"berlin"}},
		Entities: slices.Clone(topology.CurationEntities),
	}
	admin := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	f, err := m.PlatformFederations().Create(admin, in)
	if err != nil {
		t.Fatal(err)
	}
	if stored, err := store.Platform().Federation(t.Context(), f.ID); err != nil || stored.Name != "curation" {
		t.Fatalf("stored %+v, %v", stored, err)
	}
	user := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "u"})
	if _, err := m.PlatformFederations().List(user); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("user listing: %v", err)
	}

	bare, err := federation.New(federation.Deps{Store: struct{ federation.Store }{}})
	if err != nil {
		t.Fatal(err)
	}
	if bare.PlatformFederations() != nil {
		t.Fatal("a store without peer records has platform federations")
	}
}
